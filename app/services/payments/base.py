"""Contratos, exceções e validadores compartilhados para gateways de pagamento."""

from abc import ABC, abstractmethod
from dataclasses import dataclass
from datetime import datetime
from typing import Optional


class PaymentGatewayError(Exception):
    """Erro base ao comunicar ou validar operações de pagamento."""


class AccountNotLinkedError(PaymentGatewayError):
    """Organizador não possui conta de recebimento ativa vinculada."""


class SelfPaymentError(PaymentGatewayError):
    """Tentativa de pagamento onde o pagador é a mesma conta do recebedor."""


class InvalidPayerError(PaymentGatewayError):
    """Dados do pagador inválidos ou incompletos (e-mail, CPF/CNPJ)."""


class TokenRefreshError(PaymentGatewayError):
    """Falha ao renovar o access_token OAuth do vendedor."""


@dataclass(frozen=True)
class PixChargeResult:
    """Resultado normalizado da criação de uma cobrança Pix."""
    provider: str
    charge_id: str
    qr_code_base64: str
    emv_code: str
    expires_at: Optional[datetime] = None
    ticket_url: Optional[str] = None
    idempotency_key: Optional[str] = None


@dataclass(frozen=True)
class PaymentStatusResult:
    """Status normalizado de uma cobrança Pix."""
    status: str  # 'PAID', 'PENDING', 'EXPIRED', 'FAILED', 'REFUNDED'
    raw_status: str
    amount_cents: Optional[int] = None


def _all_digits_equal(digits: str) -> bool:
    return len(set(digits)) <= 1


def is_valid_cpf(cpf: str) -> bool:
    """Valida CPF brasileiro pelos dígitos verificadores (mod 11)."""
    digits = ''.join(ch for ch in (cpf or '') if ch.isdigit())
    if len(digits) != 11 or _all_digits_equal(digits):
        return False

    for pos in (9, 10):
        total = sum(int(digits[i]) * ((pos + 1) - i) for i in range(pos))
        expected = ((total * 10) % 11) % 10
        if int(digits[pos]) != expected:
            return False
    return True


def is_valid_cnpj(cnpj: str) -> bool:
    """Valida CNPJ brasileiro pelos dígitos verificadores (mod 11)."""
    digits = ''.join(ch for ch in (cnpj or '') if ch.isdigit())
    if len(digits) != 14 or _all_digits_equal(digits):
        return False

    weights_1 = [5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2]
    weights_2 = [6, 5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2]
    for weights, pos in ((weights_1, 12), (weights_2, 13)):
        total = sum(int(digits[i]) * weights[i] for i in range(pos))
        remainder = total % 11
        expected = 0 if remainder < 2 else 11 - remainder
        if int(digits[pos]) != expected:
            return False
    return True


def is_valid_cpf_or_cnpj(doc: str) -> tuple[bool, str, str]:
    """Retorna (valido, tipo 'CPF'|'CNPJ'|'', somente_digitos)."""
    digits = ''.join(ch for ch in (doc or '') if ch.isdigit())
    if len(digits) == 11 and is_valid_cpf(digits):
        return True, 'CPF', digits
    if len(digits) == 14 and is_valid_cnpj(digits):
        return True, 'CNPJ', digits
    return False, '', digits


def split_full_name(full_name: str) -> tuple[str, str]:
    """Separa nome completo em (first_name, last_name) para APIs de pagamento."""
    cleaned = ' '.join((full_name or '').strip().split())
    if not cleaned:
        return 'Convidado', 'QRPass'
    parts = cleaned.split(' ', 1)
    first_name = parts[0][:60]
    last_name = (parts[1] if len(parts) > 1 else parts[0])[:60]
    return first_name, last_name


class PaymentGateway(ABC):
    """Interface comum para provedores de pagamento Pix."""
    provider_name: str

    @abstractmethod
    def create_pix_charge(self, party, guest, payer_info: dict, idempotency_key: str) -> PixChargeResult:
        """Cria uma cobrança Pix e retorna seus dados normalizados."""

    @abstractmethod
    def check_payment_status(self, guest) -> PaymentStatusResult:
        """Consulta o status atualizado da cobrança diretamente na API do provedor."""
