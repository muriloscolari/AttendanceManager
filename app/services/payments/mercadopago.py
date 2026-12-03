"""Implementação oficial do Mercado Pago (OAuth 2.0 + PKCE, Pix /v1/payments e Webhooks HMAC)."""

import base64
from datetime import datetime, timedelta, timezone
from decimal import Decimal, ROUND_HALF_UP
import hashlib
import hmac
import os
import secrets
import time
from urllib.parse import urlencode, urlsplit

import requests
from flask import current_app

from app.config import Config
from app.extensions import db
from app.models import MercadoPagoAccount
from app.services.crypto import decrypt_secret, encrypt_secret
from app.services.payments.base import (
    AccountNotLinkedError,
    InvalidPayerError,
    PaymentGateway,
    PaymentGatewayError,
    PaymentStatusResult,
    PixChargeResult,
    SelfPaymentError,
    TokenRefreshError,
    is_valid_cpf_or_cnpj,
    split_full_name,
)

MP_AUTH_URL = "https://auth.mercadopago.com.br/authorization"
MP_OAUTH_TOKEN_URL = "https://api.mercadopago.com/oauth/token"
MP_USERS_ME_URL = "https://api.mercadopago.com/users/me"
MP_PAYMENTS_URL = "https://api.mercadopago.com/v1/payments"


def _mp_setting(name: str, default=None):
    val = current_app.config.get(name)
    if val not in (None, ''):
        return val
    env_val = os.environ.get(name)
    if env_val not in (None, ''):
        return env_val
    return getattr(Config, name, default)


def _ensure_aware_utc(dt: datetime) -> datetime:
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def _format_mp_expiration(dt: datetime) -> str:
    """Formata datetime no padrão ISO-8601 com milissegundos e offset exigido pelo Mercado Pago."""
    local_dt = dt.astimezone(Config.BRASILIA_TZ)
    offset = local_dt.strftime('%z')  # -0300
    formatted_offset = f"{offset[:3]}:{offset[3:]}" if len(offset) == 5 else "-03:00"
    return local_dt.strftime('%Y-%m-%dT%H:%M:%S.000') + formatted_offset


def _is_valid_mp_ticket_url(url: str | None) -> bool:
    if not url or not isinstance(url, str):
        return False
    parsed = urlsplit(url.strip())
    return (
        parsed.scheme == 'https'
        and bool(parsed.netloc)
        and (
            parsed.netloc == 'mercadopago.com.br'
            or parsed.netloc.endswith('.mercadopago.com.br')
            or parsed.netloc == 'mercadopago.com'
            or parsed.netloc.endswith('.mercadopago.com')
        )
    )


class MercadoPagoOAuthService:
    """Gerencia o fluxo OAuth 2.0 Authorization Code + PKCE e renovação de tokens."""

    @staticmethod
    def is_configured() -> bool:
        return all([
            _mp_setting('MERCADOPAGO_CLIENT_ID'),
            _mp_setting('MERCADOPAGO_CLIENT_SECRET'),
            _mp_setting('MERCADOPAGO_REDIRECT_URI'),
            _mp_setting('TOKEN_ENCRYPTION_KEY'),
        ])

    @staticmethod
    def generate_pkce_pair() -> tuple[str, str]:
        """Gera (code_verifier, code_challenge) conforme RFC 7636 S256."""
        code_verifier = secrets.token_urlsafe(64)[:96]
        digest = hashlib.sha256(code_verifier.encode('ascii')).digest()
        code_challenge = base64.urlsafe_b64encode(digest).decode('ascii').rstrip('=')
        return code_verifier, code_challenge

    @staticmethod
    def build_authorization_url(state: str, code_challenge: str | None = None) -> str:
        client_id = _mp_setting('MERCADOPAGO_CLIENT_ID')
        redirect_uri = _mp_setting('MERCADOPAGO_REDIRECT_URI')
        if not client_id or not redirect_uri:
            raise PaymentGatewayError("MERCADOPAGO_CLIENT_ID ou MERCADOPAGO_REDIRECT_URI não configurado.")

        params = {
            'client_id': client_id,
            'response_type': 'code',
            'platform_id': 'mp',
            'state': state,
            'redirect_uri': redirect_uri,
        }
        pkce_enabled = bool(_mp_setting('MERCADOPAGO_PKCE_ENABLED', True))
        if pkce_enabled and code_challenge:
            params['code_challenge'] = code_challenge
            params['code_challenge_method'] = 'S256'
        return f"{MP_AUTH_URL}?{urlencode(params)}"

    @staticmethod
    def exchange_code_for_tokens(code: str, code_verifier: str | None = None) -> dict:
        client_id = _mp_setting('MERCADOPAGO_CLIENT_ID')
        client_secret = _mp_setting('MERCADOPAGO_CLIENT_SECRET')
        redirect_uri = _mp_setting('MERCADOPAGO_REDIRECT_URI')
        if not all([client_id, client_secret, redirect_uri]):
            raise PaymentGatewayError("Credenciais OAuth do Mercado Pago incompletas.")

        payload = {
            'client_id': client_id,
            'client_secret': client_secret,
            'grant_type': 'authorization_code',
            'code': code,
            'redirect_uri': redirect_uri,
        }
        if bool(_mp_setting('MERCADOPAGO_PKCE_ENABLED', True)) and code_verifier:
            payload['code_verifier'] = code_verifier
        if bool(_mp_setting('MERCADOPAGO_TEST_MODE', False)):
            payload['test_token'] = 'true'

        headers = {
            'Accept': 'application/json',
            'Content-Type': 'application/json',
        }
        response = requests.post(MP_OAUTH_TOKEN_URL, json=payload, headers=headers, timeout=15)
        if not response.ok:
            current_app.logger.error(f"Mercado Pago OAuth token exchange erro {response.status_code}")
            raise PaymentGatewayError("Falha ao autorizar conta do Mercado Pago.")
        data = response.json()
        if not data.get('access_token') or not data.get('refresh_token') or not data.get('user_id'):
            raise PaymentGatewayError("Resposta OAuth do Mercado Pago incompleta.")
        return data

    @staticmethod
    def fetch_seller_profile(access_token: str) -> dict:
        """Consulta dados públicos básicos da conta vinculada usando Bearer header."""
        headers = {
            'Authorization': f'Bearer {access_token}',
            'Accept': 'application/json',
        }
        response = requests.get(MP_USERS_ME_URL, headers=headers, timeout=10)
        if not response.ok:
            current_app.logger.warning(f"Falha ao consultar /users/me do Mercado Pago: {response.status_code}")
            return {}
        return response.json() or {}

    @staticmethod
    def refresh_account_token(mp_account_id: int) -> str:
        """Renova o access_token com lock pessimista na linha e rotaciona o refresh_token."""
        account = (
            db.session.query(MercadoPagoAccount)
            .filter_by(id=mp_account_id)
            .with_for_update()
            .first()
        )
        if not account or not account.is_active:
            raise AccountNotLinkedError("Conta Mercado Pago do organizador está desconectada ou inativa.")

        client_id = _mp_setting('MERCADOPAGO_CLIENT_ID')
        client_secret = _mp_setting('MERCADOPAGO_CLIENT_SECRET')
        if not client_id or not client_secret:
            raise TokenRefreshError("Credenciais OAuth da plataforma não configuradas.")

        current_refresh = decrypt_secret(account.refresh_token_encrypted)
        payload = {
            'client_id': client_id,
            'client_secret': client_secret,
            'grant_type': 'refresh_token',
            'refresh_token': current_refresh,
        }
        headers = {
            'Accept': 'application/json',
            'Content-Type': 'application/json',
        }
        response = requests.post(MP_OAUTH_TOKEN_URL, json=payload, headers=headers, timeout=15)
        if response.status_code in (400, 401):
            account.is_active = False
            db.session.commit()
            current_app.logger.warning(f"OAuth refresh revogado para mp_user_id={account.mp_user_id}.")
            raise AccountNotLinkedError("Autorização do Mercado Pago expirada ou revogada pelo vendedor.")
        if not response.ok:
            current_app.logger.error(f"Erro ao renovar token Mercado Pago: {response.status_code}")
            raise TokenRefreshError("Não foi possível renovar o token do Mercado Pago.")

        data = response.json()
        new_access = data.get('access_token')
        new_refresh = data.get('refresh_token') or current_refresh
        expires_in = int(data.get('expires_in') or 15552000)
        if not new_access:
            raise TokenRefreshError("Resposta de refresh do Mercado Pago sem access_token.")

        account.access_token_encrypted = encrypt_secret(new_access)
        account.refresh_token_encrypted = encrypt_secret(new_refresh)
        account.token_expires_at = datetime.now(timezone.utc) + timedelta(seconds=expires_in)
        if data.get('scope'):
            account.scope = data['scope']
        if 'live_mode' in data:
            account.live_mode = bool(data['live_mode'])
        account.is_active = True
        db.session.commit()
        return new_access

    @classmethod
    def get_valid_access_token(cls, account: MercadoPagoAccount, force_refresh: bool = False) -> str:
        if not account or not account.is_active:
            raise AccountNotLinkedError("O organizador desta festa ainda não vinculou uma conta Mercado Pago.")

        expires_at = _ensure_aware_utc(account.token_expires_at)
        now = datetime.now(timezone.utc)
        if force_refresh or expires_at <= (now + timedelta(days=7)):
            return cls.refresh_account_token(account.id)
        return decrypt_secret(account.access_token_encrypted)


def verify_mercadopago_webhook_signature(
    x_signature: str | None,
    x_request_id: str | None,
    data_id: str | None,
    secret: str | None,
    tolerance_seconds: int = 300,
) -> bool:
    """
    Valida o header `x-signature` conforme a documentação oficial do Mercado Pago:
    manifesto: `id:[data.id_url];request-id:[x-request-id_header];ts:[ts_header];`
    (omitindo chaves ausentes) + HMAC-SHA256 em hex + janela anti-replay.
    """
    if not secret or not x_signature:
        return False

    parts = {}
    for segment in x_signature.split(','):
        if '=' not in segment:
            continue
        k, v = segment.split('=', 1)
        parts[k.strip()] = v.strip()

    ts_raw = parts.get('ts')
    v1_hex = parts.get('v1')
    if not ts_raw or not v1_hex:
        return False

    try:
        ts_val = int(ts_raw)
    except ValueError:
        return False

    # Normaliza timestamp (segundos ou milissegundos) para janela anti-replay
    ts_seconds = ts_val / 1000.0 if ts_val > 10**12 else float(ts_val)
    if tolerance_seconds > 0 and abs(time.time() - ts_seconds) > tolerance_seconds:
        return False

    manifest_parts = []
    if data_id:
        manifest_parts.append(f"id:{str(data_id).lower()};")
    if x_request_id:
        manifest_parts.append(f"request-id:{x_request_id};")
    manifest_parts.append(f"ts:{ts_raw};")
    manifest = ''.join(manifest_parts)

    expected = hmac.new(
        secret.encode('utf-8'),
        manifest.encode('utf-8'),
        hashlib.sha256,
    ).hexdigest()
    return hmac.compare_digest(expected.lower(), v1_hex.lower())


class MercadoPagoGateway(PaymentGateway):
    """Gateway Pix via Checkout Transparente (/v1/payments) com conta OAuth do organizador."""
    provider_name = 'mercadopago'

    def _get_seller_account(self, party) -> MercadoPagoAccount:
        owner = party.owner
        if not owner or not owner.has_active_mercadopago:
            raise AccountNotLinkedError(
                "O organizador desta festa ainda não conectou sua conta do Mercado Pago para receber pagamentos."
            )
        return owner.mp_account

    def _compute_application_fee(self, amount: Decimal) -> Decimal | None:
        fee_percent = Decimal(str(_mp_setting('MERCADOPAGO_PLATFORM_FEE_PERCENT', 0.0) or 0.0))
        if fee_percent <= Decimal('0'):
            return None
        fee = (amount * fee_percent / Decimal('100')).quantize(Decimal('0.01'), rounding=ROUND_HALF_UP)
        if fee <= Decimal('0') or fee >= amount:
            return None
        return fee

    def create_pix_charge(self, party, guest, payer_info: dict, idempotency_key: str) -> PixChargeResult:
        account = self._get_seller_account(party)

        payer_email = (payer_info.get('email') or '').strip().lower()
        if not payer_email or '@' not in payer_email:
            raise InvalidPayerError("Informe um e-mail válido para gerar o Pix.")

        if account.mp_email and payer_email == account.mp_email.strip().lower():
            raise SelfPaymentError(
                "Não é possível gerar um Pix usando o mesmo e-mail da conta Mercado Pago do organizador."
            )

        valid_doc, doc_type, doc_digits = is_valid_cpf_or_cnpj(payer_info.get('tax_id', ''))
        if not valid_doc:
            raise InvalidPayerError("Informe um CPF ou CNPJ válido para gerar o Pix.")

        amount = Decimal(str(party.ticket_price)).quantize(Decimal('0.01'), rounding=ROUND_HALF_UP)
        if amount <= Decimal('0'):
            raise PaymentGatewayError("O valor do ingresso deve ser maior que zero.")

        exp_minutes = int(_mp_setting('MERCADOPAGO_PIX_EXPIRATION_MINUTES', 60) or 60)
        expires_at = datetime.now(timezone.utc) + timedelta(minutes=exp_minutes)
        first_name, last_name = split_full_name(payer_info.get('name') or guest.name)

        payload = {
            "transaction_amount": float(amount),
            "description": f"Ingresso {party.name} - {guest.name}"[:250],
            "payment_method_id": "pix",
            "date_of_expiration": _format_mp_expiration(expires_at),
            "external_reference": guest.qr_hash,
            "payer": {
                "email": payer_email,
                "first_name": first_name,
                "last_name": last_name,
                "identification": {
                    "type": doc_type,
                    "number": doc_digits,
                },
            },
        }

        app_fee = self._compute_application_fee(amount)
        if app_fee is not None:
            payload["application_fee"] = float(app_fee)

        access_token = MercadoPagoOAuthService.get_valid_access_token(account)
        response = self._post_payment(payload, access_token, idempotency_key)
        if response.status_code == 401:
            access_token = MercadoPagoOAuthService.get_valid_access_token(account, force_refresh=True)
            response = self._post_payment(payload, access_token, idempotency_key)

        if not response.ok:
            self._handle_payment_error(response)

        data = response.json()
        poi = data.get('point_of_interaction') or {}
        tx_data = poi.get('transaction_data') or {}
        charge_id = data.get('id')
        qr_code = tx_data.get('qr_code')
        qr_code_base64 = tx_data.get('qr_code_base64')
        ticket_url = tx_data.get('ticket_url')

        if not all([charge_id, qr_code, qr_code_base64]):
            raise PaymentGatewayError("Resposta do Mercado Pago incompleta (sem dados de QR Code Pix).")

        safe_ticket_url = ticket_url if _is_valid_mp_ticket_url(ticket_url) else None

        return PixChargeResult(
            provider=self.provider_name,
            charge_id=str(charge_id),
            qr_code_base64=qr_code_base64,
            emv_code=qr_code,
            expires_at=expires_at,
            ticket_url=safe_ticket_url,
            idempotency_key=idempotency_key,
        )

    @staticmethod
    def _post_payment(payload: dict, access_token: str, idempotency_key: str) -> requests.Response:
        headers = {
            "Authorization": f"Bearer {access_token}",
            "Accept": "application/json",
            "Content-Type": "application/json",
            "X-Idempotency-Key": idempotency_key,
        }
        current_app.logger.info("Chamando Mercado Pago POST /v1/payments (Pix).")
        return requests.post(MP_PAYMENTS_URL, json=payload, headers=headers, timeout=15)

    @staticmethod
    def _handle_payment_error(response: requests.Response) -> None:
        text_lower = (response.text or '').lower()
        current_app.logger.error(f"Mercado Pago /v1/payments erro {response.status_code}: {response.text[:300]}")
        if 'user_allowed_only_in_test' in text_lower:
            raise InvalidPayerError(
                "A conta Mercado Pago conectada é uma conta de teste (sandbox): o e-mail do comprador também precisa ser de uma conta de teste (@testuser.com)."
            )
        if 'same_user' in text_lower or 'cannot pay to yourself' in text_lower or ('collector' in text_lower and 'payer' in text_lower):
            raise SelfPaymentError("O Mercado Pago não permite pagar uma cobrança usando a mesma conta do recebedor.")
        if response.status_code == 400 and ('identification' in text_lower or 'email' in text_lower or 'payer' in text_lower):
            raise InvalidPayerError("Dados do pagador (E-mail ou CPF/CNPJ) rejeitados pelo Mercado Pago.")
        raise PaymentGatewayError(f"Erro ao comunicar com o Mercado Pago (HTTP {response.status_code}).")

    def fetch_payment(self, party, payment_id: str) -> dict:
        """Busca os dados autoritativos do pagamento em GET /v1/payments/{id}."""
        account = self._get_seller_account(party)
        access_token = MercadoPagoOAuthService.get_valid_access_token(account)

        def _get(token: str) -> requests.Response:
            return requests.get(
                f"{MP_PAYMENTS_URL}/{payment_id}",
                headers={
                    "Authorization": f"Bearer {token}",
                    "Accept": "application/json",
                },
                timeout=10,
            )

        response = _get(access_token)
        if response.status_code == 401:
            access_token = MercadoPagoOAuthService.get_valid_access_token(account, force_refresh=True)
            response = _get(access_token)

        if not response.ok:
            current_app.logger.error(f"Mercado Pago GET /v1/payments/{payment_id} erro {response.status_code}")
            raise PaymentGatewayError(f"Falha ao consultar pagamento no Mercado Pago (HTTP {response.status_code}).")
        return response.json()

    def validate_payment_invariants(self, guest, payment_data: dict) -> PaymentStatusResult:
        """Valida status e todas as invariantes financeiras antes de liberar o ingresso."""
        raw_status = str(payment_data.get('status') or '').lower()
        amount_val = payment_data.get('transaction_amount')
        amount_cents = int(round(float(amount_val) * 100)) if amount_val is not None else None

        if raw_status == 'approved':
            account = self._get_seller_account(guest.party)
            expected_cents = int(round(float(
                guest.purchase_price if guest.purchase_price is not None else guest.party.ticket_price or 0
            ) * 100))
            expected_live_mode = not bool(_mp_setting('MERCADOPAGO_TEST_MODE', False))

            if payment_data.get('payment_method_id') != 'pix':
                raise PaymentGatewayError("Método de pagamento divergente do esperado (Pix).")
            if payment_data.get('currency_id') != 'BRL':
                raise PaymentGatewayError("Moeda divergente da esperada (BRL).")
            if expected_cents > 0 and (amount_cents is None or amount_cents < expected_cents):
                raise PaymentGatewayError("Valor pago menor que o valor do ingresso.")
            if payment_data.get('external_reference') != guest.qr_hash:
                raise PaymentGatewayError("Referência externa divergente do ingresso.")
            if str(payment_data.get('collector_id') or '') != str(account.mp_user_id):
                raise PaymentGatewayError("Recebedor (collector_id) divergente do dono da festa.")
            if 'live_mode' in payment_data and bool(payment_data.get('live_mode')) != expected_live_mode:
                raise PaymentGatewayError("Ambiente (live_mode) divergente da configuração da aplicação.")

            return PaymentStatusResult(status='PAID', raw_status=raw_status, amount_cents=amount_cents)

        if raw_status in ('refunded', 'charged_back'):
            return PaymentStatusResult(status='REFUNDED', raw_status=raw_status, amount_cents=amount_cents)

        if raw_status in ('cancelled', 'rejected'):
            return PaymentStatusResult(status='EXPIRED', raw_status=raw_status, amount_cents=amount_cents)

        return PaymentStatusResult(status='PENDING', raw_status=raw_status, amount_cents=amount_cents)

    def check_payment_status(self, guest) -> PaymentStatusResult:
        payment_data = self.fetch_payment(guest.party, guest.payment_charge_id)
        return self.validate_payment_invariants(guest, payment_data)
