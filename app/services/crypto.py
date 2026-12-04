"""Criptografia autenticada (Fernet) para segredos armazenados em banco."""

import os
from cryptography.fernet import Fernet, InvalidToken
from flask import current_app
from app.config import Config


def _get_fernet() -> Fernet:
    """Retorna instância Fernet configurada via TOKEN_ENCRYPTION_KEY (fail-closed)."""
    key = (
        current_app.config.get('TOKEN_ENCRYPTION_KEY')
        or os.environ.get('TOKEN_ENCRYPTION_KEY')
        or Config.TOKEN_ENCRYPTION_KEY
    )
    if not key or not isinstance(key, str):
        raise RuntimeError(
            "TOKEN_ENCRYPTION_KEY não configurada. Impossível cifrar ou decifrar tokens OAuth."
        )
    try:
        return Fernet(key.strip().encode('ascii'))
    except Exception as exc:
        raise RuntimeError("TOKEN_ENCRYPTION_KEY inválida (esperada chave Fernet base64 de 32 bytes).") from exc


def encrypt_secret(plaintext: str) -> str:
    """Cifra um segredo em texto plano usando Fernet (AES-128-CBC + HMAC-SHA256)."""
    if not plaintext or not isinstance(plaintext, str):
        raise ValueError("Segredo vazio ou inválido para criptografia.")
    return _get_fernet().encrypt(plaintext.encode('utf-8')).decode('ascii')


def decrypt_secret(ciphertext: str) -> str:
    """Decifra um segredo previamente cifrado com encrypt_secret."""
    if not ciphertext or not isinstance(ciphertext, str):
        raise ValueError("Ciphertext vazio ou inválido.")
    try:
        return _get_fernet().decrypt(ciphertext.encode('ascii')).decode('utf-8')
    except InvalidToken as exc:
        raise RuntimeError("Falha ao decifrar token OAuth: assinatura inválida ou chave divergente.") from exc
