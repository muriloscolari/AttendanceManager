from urllib.parse import urlsplit

from flask import abort, request
from flask_login import current_user

def check_collaboration_permission(party):
    if party.user_id != current_user.id and current_user not in party.collaborators:
        abort(403)

def safe_redirect_target(target, fallback):
    """Aceita apenas URLs relativas ou absolutas do próprio host (anti open redirect)."""
    if not target or not isinstance(target, str):
        return fallback
    # Rejeita caracteres de controle usados em bypass de parser/header
    if any(ord(ch) < 0x20 or ord(ch) == 0x7f for ch in target):
        return fallback
    if '\\' in target:
        return fallback
    parsed = urlsplit(target)
    if parsed.scheme or parsed.netloc:
        host = urlsplit(request.host_url)
        if parsed.scheme not in ('http', 'https') or parsed.netloc != host.netloc:
            return fallback
    elif not target.startswith('/') or target.startswith('//'):
        return fallback
    return target
