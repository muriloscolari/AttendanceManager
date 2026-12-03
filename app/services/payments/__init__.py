"""Camada de abstração de gateways de pagamento (Mercado Pago principal + AbacatePay legado)."""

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
from app.services.payments.factory import get_active_provider_name, get_payment_gateway

__all__ = [
    'AccountNotLinkedError',
    'InvalidPayerError',
    'PaymentGateway',
    'PaymentGatewayError',
    'PaymentStatusResult',
    'PixChargeResult',
    'SelfPaymentError',
    'TokenRefreshError',
    'get_active_provider_name',
    'get_payment_gateway',
    'is_valid_cpf_or_cnpj',
    'split_full_name',
]
