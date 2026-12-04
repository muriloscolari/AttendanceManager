"""Limitador de taxa em memória (sliding window) para endpoints sensíveis.

Protege contra força bruta de credenciais, enumeração de códigos de evento
e abuso na geração de cobranças. É propositalmente simples e thread-safe;
em múltiplos workers cada processo mantém a sua própria janela, o que ainda
reduz drasticamente a taxa de tentativas por conexão.
"""

import threading
import time
from collections import OrderedDict, deque

from flask import current_app, request


class SlidingWindowRateLimiter:
    """Janela deslizante com limite de eventos por chave e expiração de chaves."""

    def __init__(self, max_events: int, window_seconds: float, max_keys: int = 5000):
        self._max_events = max(1, int(max_events))
        self._window = max(1.0, float(window_seconds))
        self._max_keys = max(1, int(max_keys))
        self._events = OrderedDict()
        self._lock = threading.Lock()

    def is_allowed(self, key: str) -> bool:
        now = time.monotonic()
        with self._lock:
            bucket = self._events.get(key)
            if bucket is None:
                bucket = deque()
                self._events[key] = bucket
            else:
                self._events.move_to_end(key)

            while bucket and (now - bucket[0]) > self._window:
                bucket.popleft()

            if len(bucket) >= self._max_events:
                return False

            bucket.append(now)

            # Evita crescimento ilimitado de memória: descarta as chaves mais
            # antigas quando o teto é atingido.
            if len(self._events) > self._max_keys:
                self._events.popitem(last=False)
            return True


# Janelas generosas o bastante para usuários legítimos, apertadas para abuso.
login_limiter = SlidingWindowRateLimiter(max_events=20, window_seconds=300)
signup_limiter = SlidingWindowRateLimiter(max_events=10, window_seconds=3600)
scanner_limiter = SlidingWindowRateLimiter(max_events=30, window_seconds=300)
payment_limiter = SlidingWindowRateLimiter(max_events=20, window_seconds=300)


def client_key() -> str:
    """Identifica o cliente por IP (ProxyFix já normaliza atrás do proxy)."""
    return request.remote_addr or "unknown"


def rate_limit_allows(limiter: SlidingWindowRateLimiter) -> bool:
    """Atalho que desativa o limite em ambiente de testes."""
    if current_app.config.get("TESTING"):
        return True
    return limiter.is_allowed(client_key())
