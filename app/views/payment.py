import base64
from datetime import datetime, timedelta, timezone
import hashlib
import hmac
import os
import secrets
import string
import time
import uuid

from flask import Blueprint, render_template, redirect, url_for, flash, request, jsonify, current_app, abort, session
from flask_login import login_required, current_user

from app.models import Party, Guest, MercadoPagoAccount
from app.extensions import db, csrf
from app.config import Config
from app.services.crypto import encrypt_secret
from app.services.payments import (
    AccountNotLinkedError,
    InvalidPayerError,
    PaymentGatewayError,
    SelfPaymentError,
    get_active_provider_name,
    get_payment_gateway,
    is_valid_cpf_or_cnpj,
)
from app.services.payments.mercadopago import (
    MercadoPagoGateway,
    MercadoPagoOAuthService,
    verify_mercadopago_webhook_signature,
)
from app.services.ratelimit import payment_limiter, rate_limit_allows
from app.utils import (
    generate_unique_code,
    save_base64_as_png,
    delete_pix_qr_code_file,
)
from app.views import check_collaboration_permission, safe_redirect_target

bp = Blueprint('payment', __name__)


def _ensure_aware_utc(dt: datetime | None) -> datetime | None:
    if dt is None:
        return None
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def _is_pix_expired(guest: Guest) -> bool:
    now = datetime.now(timezone.utc)
    if guest.pix_expires_at:
        return now >= _ensure_aware_utc(guest.pix_expires_at)
    if guest.pix_created_at:
        created = _ensure_aware_utc(guest.pix_created_at)
        return now >= (created + timedelta(seconds=3600))
    return False


def _find_guest_by_payment_token(token: str) -> Guest | None:
    """
    Busca cobrança pelo `payment_token` CSPRNG.
    Fallback por `payment_charge_id` é restrito exclusivamente ao legado AbacatePay,
    evitando enumeração de IDs numéricos sequenciais do Mercado Pago (IDOR).
    """
    if not token:
        return None
    guest = Guest.query.filter_by(payment_token=token).first()
    if guest:
        return guest
    return Guest.query.filter_by(payment_charge_id=token, payment_provider='abacatepay').first()


def _public_payment_identifier(guest: Guest) -> str:
    return guest.payment_token or guest.payment_charge_id or ''


def _persist_pix_charge(guest: Guest, charge, ticket_price: float) -> None:
    qr_filename = save_base64_as_png(charge.qr_code_base64, f"{charge.provider}_{charge.charge_id}")
    if not qr_filename:
        raise ValueError("Falha ao criar o arquivo PNG do QR Code.")

    if guest.pix_qr_code_filename:
        delete_pix_qr_code_file(guest)

    if not guest.payment_token:
        guest.payment_token = secrets.token_urlsafe(24)

    guest.payment_provider = charge.provider
    guest.payment_charge_id = charge.charge_id
    guest.pix_qr_code_filename = qr_filename
    guest.pix_emv_code = charge.emv_code
    guest.pix_created_at = datetime.now(Config.BRASILIA_TZ)
    guest.pix_expires_at = charge.expires_at
    guest.payment_ticket_url = charge.ticket_url
    guest.payment_idempotency_key = charge.idempotency_key
    guest.purchase_price = ticket_price


def _apply_status_transition(guest_id: int, status_result) -> tuple[Guest, str]:
    """Aplica transição de status com lock pessimista na linha Guest."""
    guest = db.session.query(Guest).filter_by(id=guest_id).with_for_update().first()
    if not guest:
        abort(404)

    if status_result.status == 'PAID':
        if guest.payment_status != 'paid':
            guest.payment_status = 'paid'
            if guest.purchase_price is None:
                guest.purchase_price = guest.party.ticket_price
            db.session.commit()
            delete_pix_qr_code_file(guest)
            return guest, 'PAID_NEW'
        delete_pix_qr_code_file(guest)
        return guest, 'PAID_EXISTING'

    if status_result.status == 'REFUNDED':
        if guest.payment_status != 'refunded':
            guest.payment_status = 'refunded'
            db.session.commit()
        return guest, 'REFUNDED'

    if status_result.status in ('EXPIRED', 'FAILED'):
        if guest.payment_status in ['pending', 'pending_owner_invite']:
            guest.payment_status = 'failed'
            db.session.commit()
        return guest, 'EXPIRED'

    return guest, status_result.status


# ==============================================================================
# OAUTH 2.0 + PKCE — VÍNCULO DE CONTA MERCADO PAGO DO ORGANIZADOR
# ==============================================================================

@bp.route('/integrations/mercadopago/connect')
@login_required
def mercadopago_connect():
    if not MercadoPagoOAuthService.is_configured():
        flash('Integração com Mercado Pago ainda não foi configurada no servidor.', 'danger')
        return redirect(url_for('main.dashboard'))

    next_target = safe_redirect_target(request.args.get('next'), url_for('main.dashboard'))
    state = secrets.token_urlsafe(32)
    code_verifier, code_challenge = MercadoPagoOAuthService.generate_pkce_pair()

    session['mp_oauth'] = {
        'state': state,
        'code_verifier': code_verifier,
        'user_id': current_user.id,
        'created_at': int(time.time()),
        'next': next_target,
    }
    auth_url = MercadoPagoOAuthService.build_authorization_url(state=state, code_challenge=code_challenge)
    return redirect(auth_url)


@bp.route('/integrations/mercadopago/callback')
@login_required
def mercadopago_callback():
    oauth_ctx = session.pop('mp_oauth', None)
    fallback = url_for('main.dashboard')

    if request.args.get('error'):
        flash('Autorização com o Mercado Pago foi cancelada ou negada.', 'warning')
        return redirect(safe_redirect_target(oauth_ctx.get('next') if oauth_ctx else None, fallback))

    if not isinstance(oauth_ctx, dict):
        flash('Sessão de autorização inválida ou expirada. Tente conectar novamente.', 'danger')
        return redirect(fallback)

    next_target = safe_redirect_target(oauth_ctx.get('next'), fallback)

    if oauth_ctx.get('user_id') != current_user.id:
        flash('Sessão de usuário divergente na autorização OAuth.', 'danger')
        return redirect(fallback)

    created_at = int(oauth_ctx.get('created_at') or 0)
    if (int(time.time()) - created_at) > 600:
        flash('O tempo para concluir a autorização expirou (10 minutos). Tente novamente.', 'warning')
        return redirect(next_target)

    returned_state = request.args.get('state', '')
    expected_state = oauth_ctx.get('state', '')
    if not expected_state or not returned_state or not hmac.compare_digest(str(expected_state), str(returned_state)):
        flash('Validação de segurança (state) falhou. Tente conectar novamente.', 'danger')
        return redirect(next_target)

    code = (request.args.get('code') or '').strip()
    if not code:
        flash('Código de autorização do Mercado Pago não foi recebido.', 'danger')
        return redirect(next_target)

    try:
        token_data = MercadoPagoOAuthService.exchange_code_for_tokens(
            code=code,
            code_verifier=oauth_ctx.get('code_verifier'),
        )
        mp_user_id = str(token_data['user_id'])

        existing_other = MercadoPagoAccount.query.filter(
            MercadoPagoAccount.mp_user_id == mp_user_id,
            MercadoPagoAccount.user_id != current_user.id,
        ).first()
        if existing_other:
            flash(
                'Esta conta do Mercado Pago já está vinculada a outro usuário da Entriq. Desvincule-a primeiro.',
                'danger',
            )
            return redirect(next_target)

        profile = MercadoPagoOAuthService.fetch_seller_profile(token_data['access_token'])
        expires_in = int(token_data.get('expires_in') or 15552000)
        expires_at = datetime.now(timezone.utc) + timedelta(seconds=expires_in)

        account = MercadoPagoAccount.query.filter_by(user_id=current_user.id).first()
        if not account:
            account = MercadoPagoAccount(user_id=current_user.id, mp_user_id=mp_user_id,
                                         access_token_encrypted='', refresh_token_encrypted='',
                                         token_expires_at=expires_at)
            db.session.add(account)

        account.mp_user_id = mp_user_id
        account.mp_email = (profile.get('email') or '').strip().lower() or account.mp_email
        account.mp_nickname = profile.get('nickname') or account.mp_nickname
        account.public_key = token_data.get('public_key') or account.public_key
        account.access_token_encrypted = encrypt_secret(token_data['access_token'])
        account.refresh_token_encrypted = encrypt_secret(token_data['refresh_token'])
        account.scope = token_data.get('scope')
        account.live_mode = bool(token_data.get('live_mode', True))
        account.token_expires_at = expires_at
        account.is_active = True
        db.session.commit()

        flash('Conta Mercado Pago vinculada com sucesso! Seus pagamentos Pix cairão direto nela.', 'success')
    except Exception as exc:
        current_app.logger.error(f"Erro no callback OAuth Mercado Pago: {exc}")
        db.session.rollback()
        flash('Não foi possível concluir o vínculo com o Mercado Pago. Tente novamente.', 'danger')

    return redirect(next_target)


@bp.route('/integrations/mercadopago/disconnect', methods=['POST'])
@login_required
def mercadopago_disconnect():
    next_target = safe_redirect_target(request.form.get('next'), url_for('main.dashboard'))
    account = MercadoPagoAccount.query.filter_by(user_id=current_user.id).first()
    if account:
        db.session.delete(account)
        db.session.commit()
        flash('Conta do Mercado Pago desconectada com sucesso.', 'info')
    else:
        flash('Nenhuma conta do Mercado Pago estava vinculada.', 'info')
    return redirect(next_target)


# ==============================================================================
# ROTAS DE PAGAMENTO PIX (MERCADO PAGO PRINCIPAL + ABACATEPAY LEGADO)
# ==============================================================================

@bp.route('/party/<int:party_id>/register_guest_for_payment', methods=['POST'])
@login_required
def register_guest_for_payment(party_id):
    party = db.session.get(Party, party_id) or abort(404)
    check_collaboration_permission(party)
    if not rate_limit_allows(payment_limiter):
        return jsonify({'status': 'error', 'message': 'Muitas tentativas. Tente novamente em alguns minutos.'}), 429

    data = request.get_json(silent=True) or {}
    guest_name = str(data.get('guest_name_for_payment', '')).strip()

    if party.ticket_price <= 0:
        return jsonify({'status': 'error', 'message': 'Defina um preço para o ingresso nas opções do evento.'}), 400
    if not guest_name or len(guest_name) > 100:
        return jsonify({'status': 'error', 'message': 'Nome do convidado para pagamento é obrigatório (até 100 caracteres).'}), 400

    provider_name = get_active_provider_name()

    if provider_name == 'mercadopago':
        if not party.owner.has_active_mercadopago:
            if party.user_id == current_user.id:
                connect_url = url_for(
                    'payment.mercadopago_connect',
                    next=url_for('party.party_manager', party_id=party_id),
                )
                return jsonify({
                    'status': 'error',
                    'message': 'Conecte sua conta do Mercado Pago antes de gerar links de pagamento. Redirecionando...',
                    'action': 'redirect',
                    'url': connect_url,
                }), 400
            return jsonify({
                'status': 'error',
                'message': 'O organizador dono deste evento precisa conectar uma conta do Mercado Pago antes de gerar links pagos.',
            }), 400

        qr_hash = generate_unique_code(Guest, 'qr_hash', 32, string.ascii_letters + string.digits)
        purchase_link_id = generate_unique_code(Guest, 'purchase_link_id', 24)
        payment_token = secrets.token_urlsafe(24)

        new_guest = Guest(
            name=guest_name,
            qr_hash=qr_hash,
            party_id=party_id,
            added_by_user_id=current_user.id,
            payment_status='pending_owner_invite',
            payment_provider='mercadopago',
            payment_token=payment_token,
            purchase_link_id=purchase_link_id,
            purchase_price=party.ticket_price,
        )
        db.session.add(new_guest)
        db.session.commit()

        payment_link = url_for('payment.buy_ticket_owner_invite', purchase_link_id=purchase_link_id, _external=True)
        return jsonify({
            'status': 'success',
            'message': f'Link de pagamento gerado para {guest_name}.',
            'payment_link': payment_link,
        })

    # Fallback AbacatePay (preservado)
    if not current_user.tax_id or not current_user.cellphone:
        next_url = url_for('party.party_manager', party_id=party_id)
        complete_profile_url = url_for('main.complete_profile', next=next_url)
        return jsonify({
            'status': 'error',
            'message': 'Seu perfil precisa ter CPF/CNPJ e Telefone para gerar links de pagamento. Redirecionando...',
            'action': 'redirect',
            'url': complete_profile_url,
        }), 400

    qr_hash = generate_unique_code(Guest, 'qr_hash', 32, string.ascii_letters + string.digits)
    purchase_link_id = generate_unique_code(Guest, 'purchase_link_id', 24)

    try:
        gateway = get_payment_gateway('abacatepay')
        payer_info = {
            "name": guest_name,
            "email": current_user.email,
            "tax_id": current_user.tax_id,
            "cellphone": current_user.cellphone,
        }
        new_guest = Guest(
            name=guest_name,
            qr_hash=qr_hash,
            party_id=party_id,
            added_by_user_id=current_user.id,
            payment_status='pending_owner_invite',
            payment_provider='abacatepay',
            purchase_link_id=purchase_link_id,
            purchase_price=party.ticket_price,
        )
        charge = gateway.create_pix_charge(
            party=party,
            guest=new_guest,
            payer_info=payer_info,
            idempotency_key=uuid.uuid4().hex,
        )
        _persist_pix_charge(new_guest, charge, party.ticket_price)
        db.session.add(new_guest)
        db.session.commit()

        payment_link = url_for('payment.buy_ticket_owner_invite', purchase_link_id=purchase_link_id, _external=True)
        return jsonify({
            'status': 'success',
            'message': f'Link de pagamento gerado para {guest_name}.',
            'payment_link': payment_link,
        })
    except Exception as e:
        current_app.logger.error(f"Erro ao gerar link de pagamento: {e}")
        return jsonify({'status': 'error', 'message': 'Erro ao se comunicar com o serviço de pagamento.'}), 500


@bp.route('/buy_ticket/owner_invite/<string:purchase_link_id>', methods=['GET', 'POST'])
def buy_ticket_owner_invite(purchase_link_id):
    guest = Guest.query.filter_by(purchase_link_id=purchase_link_id).first_or_404()
    party = guest.party

    if guest.payment_status == 'paid':
        ident = _public_payment_identifier(guest)
        if ident:
            return redirect(url_for('payment.show_ticket_payment', payment_token=ident))
        return render_template('show_ticket_payment.html', guest=guest, payment_pending=False)

    if guest.payment_status == 'refunded':
        flash('Este ingresso foi estornado e não é mais válido.', 'danger')
        return redirect(url_for('public.public_party_page', shareable_link_id=party.shareable_link_id))

    if (
        guest.payment_charge_id
        and guest.pix_qr_code_filename
        and guest.payment_status in ['pending', 'pending_owner_invite']
        and not _is_pix_expired(guest)
    ):
        return redirect(url_for('payment.show_ticket_payment', payment_token=_public_payment_identifier(guest)))

    provider_name = guest.payment_provider or get_active_provider_name()
    if provider_name == 'mercadopago':
        if not party.owner.has_active_mercadopago:
            flash('O organizador ainda não conectou sua conta de recebimento. Tente mais tarde.', 'warning')
            return render_template('buy_ticket_owner_invite.html', guest=guest, party=party,
                                   ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                                   mp_unavailable=True)

        if request.method == 'POST':
            if not rate_limit_allows(payment_limiter):
                flash('Muitas tentativas em pouco tempo. Aguarde alguns minutos e tente novamente.', 'danger')
                return render_template(
                    'buy_ticket_owner_invite.html', guest=guest, party=party,
                    ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                ), 429

            payer_email = (request.form.get('payer_email') or '').strip().lower()
            payer_tax_id = (request.form.get('payer_tax_id') or '').strip()
            valid_doc, _, doc_digits = is_valid_cpf_or_cnpj(payer_tax_id)

            if not payer_email or '@' not in payer_email:
                flash('Informe um e-mail válido para gerar o Pix.', 'danger')
                return render_template('buy_ticket_owner_invite.html', guest=guest, party=party,
                                       ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                                       payer_email=payer_email, payer_tax_id=payer_tax_id)

            if not valid_doc:
                flash('Informe um CPF ou CNPJ válido (apenas números).', 'danger')
                return render_template('buy_ticket_owner_invite.html', guest=guest, party=party,
                                       ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                                       payer_email=payer_email, payer_tax_id=payer_tax_id)

            try:
                gateway = get_payment_gateway('mercadopago')
                idempotency_key = uuid.uuid4().hex
                charge = gateway.create_pix_charge(
                    party=party,
                    guest=guest,
                    payer_info={"name": guest.name, "email": payer_email, "tax_id": doc_digits},
                    idempotency_key=idempotency_key,
                )
                guest.payment_status = 'pending_owner_invite'
                _persist_pix_charge(guest, charge, party.ticket_price)
                db.session.commit()
                return redirect(url_for('payment.show_ticket_payment', payment_token=_public_payment_identifier(guest)))
            except (SelfPaymentError, InvalidPayerError, AccountNotLinkedError) as user_err:
                flash(str(user_err), 'danger')
                return render_template('buy_ticket_owner_invite.html', guest=guest, party=party,
                                       ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                                       payer_email=payer_email, payer_tax_id=payer_tax_id)
            except Exception as exc:
                current_app.logger.error(f"Erro Mercado Pago ao gerar Pix de convite: {exc}")
                flash('Não foi possível gerar a cobrança Pix. Tente novamente.', 'danger')
                return render_template('buy_ticket_owner_invite.html', guest=guest, party=party,
                                       ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
                                       payer_email=payer_email, payer_tax_id=payer_tax_id)

        default_email = current_user.email if current_user.is_authenticated else ''
        default_doc = current_user.tax_id if (current_user.is_authenticated and current_user.tax_id) else ''
        return render_template(
            'buy_ticket_owner_invite.html',
            guest=guest,
            party=party,
            ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
            payer_email=default_email,
            payer_tax_id=default_doc,
        )

    # Fluxo AbacatePay legado (gera imediatamente sem pedir formulário ao convidado)
    if not guest.payment_charge_id or not guest.pix_qr_code_filename or guest.payment_status == 'failed' or _is_pix_expired(guest):
        try:
            gateway = get_payment_gateway('abacatepay')
            payer_info = {
                "name": guest.name,
                "email": guest.adder.email if guest.adder and guest.adder.email else "sememail@qrpass.com.br",
                "tax_id": guest.adder.tax_id if guest.adder and guest.adder.tax_id else "00000000000",
                "cellphone": guest.adder.cellphone if guest.adder and guest.adder.cellphone else "00000000000",
            }
            charge = gateway.create_pix_charge(
                party=party,
                guest=guest,
                payer_info=payer_info,
                idempotency_key=uuid.uuid4().hex,
            )
            guest.payment_status = 'pending_owner_invite'
            _persist_pix_charge(guest, charge, party.ticket_price)
            db.session.commit()
        except Exception as e:
            current_app.logger.error(f"Erro na API ao gerar PIX para convite: {e}")
            flash('Não foi possível gerar a cobrança PIX. Tente novamente.', 'danger')
            return render_template('show_ticket_payment.html', guest=guest, payment_pending=False, error_message="Falha ao gerar Pix.")

    return redirect(url_for('payment.show_ticket_payment', payment_token=_public_payment_identifier(guest)))


@bp.route('/buy_ticket/party/<int:party_id>', methods=['GET', 'POST'])
def buy_ticket_public(party_id):
    party = db.session.get(Party, party_id) or abort(404)
    if not party.allow_public_purchase:
        flash('Compra de ingressos online não está disponível para este evento.', 'info')
        return redirect(url_for('public.public_party_page', shareable_link_id=party.shareable_link_id))

    if request.method == 'POST' and not rate_limit_allows(payment_limiter):
        flash('Muitas tentativas em pouco tempo. Aguarde alguns minutos e tente novamente.', 'danger')
        return render_template(
            'buy_ticket_public.html', party=party,
            ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','),
        ), 429

    if not current_user.is_authenticated:
        flash('Faça login ou cadastre-se para comprar seu ingresso.', 'info')
        return redirect(url_for('auth.login', next=request.url))

    if not current_user.tax_id or not current_user.cellphone:
        flash("Por favor, complete seu perfil com CPF/CNPJ e Telefone para comprar ingressos.", 'warning')
        return redirect(url_for('main.complete_profile', next=request.url))

    if party.ticket_price == 0:
        existing_guest = Guest.query.filter_by(party_id=party_id, purchased_by_user_id=current_user.id, payment_status='paid').first()
        if existing_guest:
            flash(f'Você já possui um ingresso para {party.name}! Você pode visualizá-lo abaixo.', 'info')
            return render_template('show_ticket_payment.html', guest=existing_guest, payment_pending=False)

        if request.method == 'POST':
            guest_name = (request.form.get('guest_name') or current_user.username).strip()[:100]
            if not guest_name:
                flash('Nome do convidado é obrigatório.', 'danger')
                return render_template('buy_ticket_public.html', party=party, ticket_price_display='0,00')

            qr_hash = generate_unique_code(Guest, 'qr_hash', 32, string.ascii_letters + string.digits)
            new_guest = Guest(
                name=guest_name,
                qr_hash=qr_hash,
                party_id=party_id,
                added_by_user_id=current_user.id,
                payment_status='paid',
                payment_provider='free',
                purchased_by_user_id=current_user.id,
                purchase_price=0.0,
            )
            db.session.add(new_guest)
            db.session.commit()
            flash(f'Seu ingresso para {party.name} está pronto! Bem-vindo(a), {guest_name}!', 'success')
            return render_template('show_ticket_payment.html', guest=new_guest, payment_pending=False)

        return render_template('buy_ticket_public.html', party=party, ticket_price_display='0,00')

    provider_name = get_active_provider_name()
    if provider_name == 'mercadopago' and not party.owner.has_active_mercadopago:
        flash('O organizador deste evento ainda não habilitou o recebimento via Mercado Pago.', 'warning')
        return redirect(url_for('public.public_party_page', shareable_link_id=party.shareable_link_id))

    if request.method == 'POST':
        guest_name = request.form.get('guest_name', current_user.username).strip()[:100]
        if not guest_name:
            flash('Nome do convidado é obrigatório.', 'danger')
            return render_template('buy_ticket_public.html', party=party, ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','))

        existing_paid_guest = Guest.query.filter_by(party_id=party_id, purchased_by_user_id=current_user.id, payment_status='paid').first()
        if existing_paid_guest:
            flash(f'Você já possui um ingresso pago para {party.name} em seu nome!', 'info')
            ident = _public_payment_identifier(existing_paid_guest)
            if ident:
                return redirect(url_for('payment.show_ticket_payment', payment_token=ident))
            return render_template('show_ticket_payment.html', guest=existing_paid_guest, payment_pending=False)

        existing_pending_guest = Guest.query.filter_by(party_id=party_id, purchased_by_user_id=current_user.id, payment_status='pending').first()
        if (
            existing_pending_guest
            and existing_pending_guest.payment_charge_id
            and existing_pending_guest.pix_qr_code_filename
            and not _is_pix_expired(existing_pending_guest)
        ):
            flash('Você já possui uma cobrança pendente para este evento.', 'info')
            return redirect(url_for('payment.show_ticket_payment', payment_token=_public_payment_identifier(existing_pending_guest)))

        try:
            gateway = get_payment_gateway(provider_name)
            if existing_pending_guest:
                guest_to_update = existing_pending_guest
                guest_to_update.name = guest_name
            else:
                qr_hash = generate_unique_code(Guest, 'qr_hash', 32, string.ascii_letters + string.digits)
                guest_to_update = Guest(
                    name=guest_name,
                    qr_hash=qr_hash,
                    party_id=party_id,
                    added_by_user_id=current_user.id,
                    purchased_by_user_id=current_user.id,
                    payment_status='pending',
                )
                db.session.add(guest_to_update)

            payer_info = {
                "name": guest_name,
                "email": current_user.email,
                "tax_id": current_user.tax_id,
                "cellphone": current_user.cellphone,
            }
            charge = gateway.create_pix_charge(
                party=party,
                guest=guest_to_update,
                payer_info=payer_info,
                idempotency_key=uuid.uuid4().hex,
            )
            guest_to_update.payment_status = 'pending'
            _persist_pix_charge(guest_to_update, charge, party.ticket_price)
            db.session.commit()
            return redirect(url_for('payment.show_ticket_payment', payment_token=_public_payment_identifier(guest_to_update)))
        except (SelfPaymentError, InvalidPayerError, AccountNotLinkedError) as user_err:
            db.session.rollback()
            flash(str(user_err), 'danger')
            return render_template('buy_ticket_public.html', party=party, ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','), guest_name=guest_name)
        except Exception as e:
            db.session.rollback()
            current_app.logger.error(f"Erro na API ao comprar ingresso: {e}")
            flash('Erro ao gerar a cobrança Pix. Tente novamente mais tarde.', 'danger')
            return render_template('buy_ticket_public.html', party=party, ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','), guest_name=guest_name)

    return render_template('buy_ticket_public.html', party=party, ticket_price_display=f"{party.ticket_price:.2f}".replace('.', ','))


@bp.route('/show_ticket_payment/<string:payment_token>')
def show_ticket_payment(payment_token):
    guest_ticket_payment = _find_guest_by_payment_token(payment_token) or abort(404)

    pix_creation_iso = guest_ticket_payment.pix_created_at.isoformat() if guest_ticket_payment.pix_created_at else None
    if guest_ticket_payment.pix_expires_at:
        pix_expires_iso = _ensure_aware_utc(guest_ticket_payment.pix_expires_at).isoformat()
    elif guest_ticket_payment.pix_created_at:
        pix_expires_iso = (_ensure_aware_utc(guest_ticket_payment.pix_created_at) + timedelta(seconds=3600)).isoformat()
    else:
        pix_expires_iso = None

    if guest_ticket_payment.payment_status == 'paid':
        flash(f"Seu ingresso para {guest_ticket_payment.party.name} já foi pago!", "success")
        return render_template(
            'show_ticket_payment.html',
            guest=guest_ticket_payment,
            payment_pending=False,
            pix_creation_iso=pix_creation_iso,
            pix_expires_iso=pix_expires_iso,
        )

    if guest_ticket_payment.payment_status in ['pending', 'pending_owner_invite']:
        return render_template(
            'show_ticket_payment.html',
            guest=guest_ticket_payment,
            payment_pending=True,
            pix_creation_iso=pix_creation_iso,
            pix_expires_iso=pix_expires_iso,
        )

    flash("Sua cobrança expirou ou foi cancelada. Por favor, gere uma nova.", "warning")
    if guest_ticket_payment.purchase_link_id:
        return redirect(url_for('payment.buy_ticket_owner_invite', purchase_link_id=guest_ticket_payment.purchase_link_id))
    if guest_ticket_payment.purchased_by_user_id:
        return redirect(url_for('payment.buy_ticket_public', party_id=guest_ticket_payment.party_id))
    return redirect(url_for('public.public_party_page', shareable_link_id=guest_ticket_payment.party.shareable_link_id))


@bp.route('/payment/check_status/<string:payment_token>')
def check_payment_status(payment_token):
    guest = _find_guest_by_payment_token(payment_token)
    if not guest:
        return jsonify({'status': 'error', 'message': 'Cobrança não encontrada.'}), 404

    if guest.payment_status == 'paid':
        return jsonify({'status': 'PAID', 'message': 'Pagamento já processado.'})
    if guest.payment_status == 'refunded':
        return jsonify({'status': 'REFUNDED'})

    if not guest.payment_charge_id:
        return jsonify({'status': 'PENDING'})

    try:
        gateway = get_payment_gateway(guest.payment_provider)
        status_result = gateway.check_payment_status(guest)
        _, transition = _apply_status_transition(guest.id, status_result)

        if transition in ('PAID_NEW', 'PAID_EXISTING'):
            return jsonify({'status': 'PAID', 'type': 'ticket_purchase', 'guest_name': guest.name})
        if transition == 'REFUNDED':
            return jsonify({'status': 'REFUNDED'})
        if transition == 'EXPIRED':
            return jsonify({'status': 'EXPIRED'})
        return jsonify({'status': status_result.status})
    except PaymentGatewayError as exc:
        current_app.logger.warning(f"Erro ao verificar status no provedor {guest.payment_provider}: {exc}")
        return jsonify({'status': 'error', 'message': 'Erro ao consultar status do pagamento.'}), 502
    except Exception as e:
        current_app.logger.error(f"Erro ao verificar status do pagamento via API: {e}")
        return jsonify({'status': 'error', 'message': 'Erro ao consultar status do pagamento.'}), 500


# ==============================================================================
# WEBHOOKS — MERCADO PAGO E ABACATEPAY
# ==============================================================================

def _mercadopago_webhook_secret() -> str:
    return (
        current_app.config.get('MERCADOPAGO_WEBHOOK_SECRET')
        or os.environ.get('MERCADOPAGO_WEBHOOK_SECRET')
        or Config.MERCADOPAGO_WEBHOOK_SECRET
        or ''
    )


@bp.route('/webhooks/mercadopago', methods=['POST'])
@csrf.exempt
def mercadopago_webhook():
    payload = request.get_json(silent=True) or {}
    data_obj = payload.get('data') if isinstance(payload.get('data'), dict) else {}
    data_id = request.args.get('data.id') or request.args.get('id') or data_obj.get('id')

    secret = _mercadopago_webhook_secret()
    tolerance = int(current_app.config.get('MERCADOPAGO_WEBHOOK_TOLERANCE_SECONDS', 300) or 300)

    if not verify_mercadopago_webhook_signature(
        x_signature=request.headers.get('x-signature'),
        x_request_id=request.headers.get('x-request-id'),
        data_id=str(data_id) if data_id is not None else None,
        secret=secret,
        tolerance_seconds=tolerance,
    ):
        current_app.logger.warning("Webhook Mercado Pago rejeitado: assinatura x-signature inválida.")
        return jsonify({'status': 'error', 'message': 'Unauthorized'}), 401

    topic = str(payload.get('type') or request.args.get('type') or request.args.get('topic') or '').lower()
    action = str(payload.get('action') or '').lower()

    # Desvinculação / revogação de conta OAuth pelo painel do vendedor no Mercado Pago
    if topic == 'mp-connect':
        # A assinatura x-signature cobre apenas `data.id`, `x-request-id` e `ts`.
        # O corpo do webhook NÃO é assinado, então `user_id` do body não pode
        # autorizar a desativação de uma conta. Usamos somente o data_id assinado.
        mp_user_id = str(data_id or '').strip()
        body_user_id = str(payload.get('user_id') or '').strip()
        if body_user_id and mp_user_id and body_user_id != mp_user_id:
            current_app.logger.warning(
                "Webhook mp-connect ignorado: user_id do corpo diverge do data.id assinado."
            )
            return jsonify({'status': 'received'}), 200
        if not mp_user_id:
            current_app.logger.warning(
                "Webhook mp-connect ignorado: ausência de data.id assinado."
            )
            return jsonify({'status': 'received'}), 200
        if 'deauthorized' in action or 'unlink' in action or 'revoked' in action or action == 'deleted':
            account = MercadoPagoAccount.query.filter_by(mp_user_id=mp_user_id).first()
            if account:
                account.is_active = False
                db.session.commit()
                current_app.logger.info(f"Conta Mercado Pago mp_user_id={mp_user_id} desativada via webhook mp-connect.")
        return jsonify({'status': 'received'}), 200

    if topic != 'payment' or not data_id:
        return jsonify({'status': 'received', 'message': 'Event ignored'}), 200

    charge_id = str(data_id)
    guest = (
        db.session.query(Guest)
        .filter_by(payment_charge_id=charge_id, payment_provider='mercadopago')
        .with_for_update()
        .first()
    )
    if not guest:
        return jsonify({'status': 'received', 'message': 'Unknown payment'}), 200

    gateway = MercadoPagoGateway()
    try:
        payment_data = gateway.fetch_payment(guest.party, charge_id)
        status_result = gateway.validate_payment_invariants(guest, payment_data)
    except PaymentGatewayError as exc:
        current_app.logger.warning(f"Webhook Mercado Pago rejeitado/falhou na validação para {charge_id}: {exc}")
        return jsonify({'status': 'error', 'message': 'Verification failed'}), 400
    except Exception as exc:
        current_app.logger.error(f"Erro ao confirmar webhook no Mercado Pago para {charge_id}: {exc}")
        return jsonify({'status': 'error', 'message': 'Provider verification error'}), 502

    _apply_status_transition(guest.id, status_result)
    return jsonify({'status': 'success', 'payment_status': status_result.status}), 200


def _secure_equals(left, right):
    """Compara strings de forma constante, sem explodir com tipos inesperados."""
    try:
        return hmac.compare_digest(str(left), str(right))
    except (TypeError, ValueError):
        return False


def _webhook_authenticated():
    """
    Valida o webhook do AbacatePay por segredo compartilhado.

    Aceita `?webhookSecret=` (v2), `?secret=` (v1), headers de segredo ou assinatura
    HMAC-SHA256 do corpo (`sha256=<hex>` ou base64). Falha fechado se não configurado.
    """
    secret = (
        current_app.config.get('ABACATE_WEBHOOK_SECRET')
        or os.environ.get('ABACATE_WEBHOOK_SECRET')
        or Config.ABACATE_WEBHOOK_SECRET
        or ''
    )
    if not secret:
        current_app.logger.error("ABACATE_WEBHOOK_SECRET não configurado; webhook rejeitado.")
        return False

    provided = (
        request.args.get('webhookSecret')
        or request.args.get('secret')
        or request.headers.get('X-Webhook-Secret')
        or request.headers.get('X-Abacatepay-Secret')
        or request.headers.get('X-AbacatePay-Webhook-Secret')
    )
    if provided and _secure_equals(provided, secret):
        return True

    signature = (
        request.headers.get('X-Webhook-Signature')
        or request.headers.get('X-Abacatepay-Signature')
    )
    if signature:
        raw_body = request.get_data(cache=True) or b''
        digest = hmac.new(secret.encode('utf-8'), raw_body, hashlib.sha256)
        candidate = signature.strip()
        if '=' in candidate:
            candidate = candidate.split('=', 1)[1].strip()
        if (
            _secure_equals(candidate.lower(), digest.hexdigest())
            or _secure_equals(candidate, base64.b64encode(digest.digest()).decode('ascii'))
        ):
            return True

    return False


@bp.route('/webhooks/abacatepay', methods=['POST'])
@csrf.exempt
def abacatepay_webhook():
    if not _webhook_authenticated():
        current_app.logger.warning("Webhook AbacatePay rejeitado: autenticação inválida.")
        return jsonify({'status': 'error', 'message': 'Unauthorized'}), 401

    payload = request.get_json(silent=True)
    if not isinstance(payload, dict) or not isinstance(payload.get('data'), dict):
        current_app.logger.warning("Webhook AbacatePay com payload inválido.")
        return jsonify({'status': 'error', 'message': 'Invalid payload'}), 400

    event_type = payload.get('event')
    data_obj = payload['data']
    if event_type == 'transparent.completed' and isinstance(data_obj.get('transparent'), dict):
        tx_obj = data_obj['transparent']
        transaction_id = tx_obj.get('id')
        paid_amount = tx_obj.get('paidAmount') if tx_obj.get('paidAmount') is not None else tx_obj.get('amount')
    elif event_type == 'pix_qr_code.paid':
        transaction_id = data_obj.get('id')
        paid_amount = data_obj.get('amount')
    else:
        return jsonify({'status': 'received', 'message': 'Event not processed'}), 200

    if not isinstance(transaction_id, str) or not transaction_id:
        return jsonify({'status': 'received', 'message': 'Event not processed'}), 200

    guest = Guest.query.filter_by(payment_charge_id=transaction_id, payment_provider='abacatepay').first()
    if not guest:
        return jsonify({'status': 'received', 'message': 'Unknown charge'}), 200

    try:
        gateway = get_payment_gateway('abacatepay')
        status_result = gateway.check_payment_status(guest)
    except Exception as e:
        current_app.logger.warning(f"Falha ao confirmar webhook na AbacatePay: {e}")
        return jsonify({'status': 'error', 'message': 'Provider verification failed'}), 502

    if status_result.status != 'PAID':
        current_app.logger.info(f"Webhook ignorado: cobrança {transaction_id} ainda não está paga.")
        return jsonify({'status': 'received', 'message': 'Payment not confirmed'}), 202

    expected_cents = int(round(float(
        guest.purchase_price if guest.purchase_price is not None else guest.party.ticket_price or 0
    ) * 100))
    # Prefere o valor informado pelo provedor (consultado via API); o campo
    # `paidAmount` do corpo só é confiável quando a assinatura HMAC cobre o body.
    authoritative_amount = status_result.amount_cents
    if authoritative_amount is None:
        authoritative_amount = paid_amount
    if expected_cents > 0:
        if not isinstance(authoritative_amount, (int, float)) or int(authoritative_amount) < expected_cents:
            current_app.logger.warning(f"Webhook rejeitado: valor pago ausente/inferior ao esperado para {transaction_id}.")
            return jsonify({'status': 'error', 'message': 'Amount mismatch'}), 400

    _apply_status_transition(guest.id, status_result)
    current_app.logger.info(f"Pagamento confirmado via webhook AbacatePay para {guest.name} (Festa: {guest.party.name})")
    return jsonify({'status': 'success', 'message': 'Guest ticket status updated'}), 200
