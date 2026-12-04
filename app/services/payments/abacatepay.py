"""Implementação do gateway AbacatePay v2 (mantida para compatibilidade/fallback)."""

from datetime import datetime, timedelta
import os
import requests
from flask import current_app

from app.config import Config
from app.services.payments.base import (
    PaymentGateway,
    PaymentGatewayError,
    PaymentStatusResult,
    PixChargeResult,
)


def _abacate_api_key() -> str:
    return (
        current_app.config.get('ABACATE_API_KEY')
        or os.environ.get('ABACATE_API_KEY')
        or Config.ABACATE_API_KEY
        or ''
    )


def create_abacatepay_charge_raw(amount: float, description: str, customer_info: dict) -> dict:
    """Chama POST /v2/transparents/create do AbacatePay e retorna o bloco `data`."""
    api_key = _abacate_api_key()
    if not api_key:
        raise PaymentGatewayError("ABACATE_API_KEY não configurada.")

    url = "https://api.abacatepay.com/v2/transparents/create"
    headers = {"Authorization": f"Bearer {api_key}", "Content-Type": "application/json"}
    pix_data = {
        "amount": int(round(amount * 100)),
        "expiresIn": 3600,
        "description": description,
    }
    if customer_info:
        pix_data["customer"] = customer_info
    payload = {
        "method": "PIX",
        "data": pix_data,
    }
    current_app.logger.info("Chamando AbacatePay v2 /transparents/create para cobrança PIX.")
    response = requests.post(url, json=payload, headers=headers, timeout=10)
    if not response.ok:
        current_app.logger.error(f"AbacatePay v2 create erro {response.status_code}: {response.text}")
    response.raise_for_status()
    data = response.json().get('data', {})
    if not all([data.get('brCodeBase64'), data.get('brCode'), data.get('id')]):
        raise ValueError("Resposta da API de PIX incompleta ou sem dados do QR Code.")
    return data


def check_abacatepay_status_raw(charge_id: str) -> dict:
    """Chama GET /v2/transparents/check do AbacatePay e retorna o bloco `data`."""
    api_key = _abacate_api_key()
    if not api_key:
        raise PaymentGatewayError("ABACATE_API_KEY não configurada.")

    url = "https://api.abacatepay.com/v2/transparents/check"
    headers = {"Authorization": f"Bearer {api_key}"}
    params = {"id": charge_id}
    current_app.logger.info(f"Chamando AbacatePay v2 /transparents/check para charge_id: {charge_id}")
    response = requests.get(url, headers=headers, params=params, timeout=10)
    if not response.ok:
        current_app.logger.error(f"AbacatePay v2 check erro {response.status_code}: {response.text}")
    response.raise_for_status()
    data = response.json().get('data', {})
    if not data.get('status'):
        raise ValueError("Resposta da API de PIX incompleta (status ausente).")
    return data


class AbacatePayGateway(PaymentGateway):
    """Gateway AbacatePay (Pix transparente v2)."""
    provider_name = 'abacatepay'

    def create_pix_charge(self, party, guest, payer_info: dict, idempotency_key: str) -> PixChargeResult:
        customer_info = {
            "name": payer_info.get("name") or guest.name,
            "email": payer_info.get("email") or "sememail@qrpass.com.br",
            "taxId": payer_info.get("tax_id") or "00000000000",
            "cellphone": payer_info.get("cellphone") or "00000000000",
        }
        description = f"Ingresso {party.name} - {guest.name}"
        data = create_abacatepay_charge_raw(
            amount=party.ticket_price,
            description=description,
            customer_info=customer_info,
        )
        return PixChargeResult(
            provider=self.provider_name,
            charge_id=str(data['id']),
            qr_code_base64=data['brCodeBase64'],
            emv_code=data['brCode'],
            expires_at=datetime.now(Config.BRASILIA_TZ) + timedelta(seconds=3600),
            ticket_url=None,
            idempotency_key=idempotency_key,
        )

    def check_payment_status(self, guest) -> PaymentStatusResult:
        data = check_abacatepay_status_raw(guest.payment_charge_id)
        raw_status = str(data.get('status') or '')
        if raw_status in ('PAID', 'APPROVED'):
            normalized = 'PAID'
        elif raw_status == 'EXPIRED':
            normalized = 'EXPIRED'
        else:
            normalized = 'PENDING'
        amount = data.get('amount')
        amount_cents = int(amount) if isinstance(amount, (int, float)) else None
        return PaymentStatusResult(
            status=normalized,
            raw_status=raw_status,
            amount_cents=amount_cents,
        )
