"""Fábrica de gateways de pagamento."""

import os
from flask import current_app
from app.config import Config
from app.services.payments.abacatepay import AbacatePayGateway
from app.services.payments.base import PaymentGateway
from app.services.payments.mercadopago import MercadoPagoGateway


def get_active_provider_name() -> str:
    """Retorna o nome do gateway principal configurado ('mercadopago' por padrão)."""
    provider = (
        current_app.config.get('PAYMENT_PROVIDER')
        or os.environ.get('PAYMENT_PROVIDER')
        or Config.PAYMENT_PROVIDER
        or 'mercadopago'
    ).strip().lower()
    return provider if provider in ('mercadopago', 'abacatepay') else 'mercadopago'


def get_payment_gateway(provider: str | None = None) -> PaymentGateway:
    """Instancia o gateway solicitado ou o gateway principal configurado."""
    chosen = (provider or get_active_provider_name()).strip().lower()
    if chosen == 'abacatepay':
        return AbacatePayGateway()
    return MercadoPagoGateway()
