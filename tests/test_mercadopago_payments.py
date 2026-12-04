"""Suíte de testes automatizados para Mercado Pago (Pix + OAuth/PKCE + Webhooks) e legado AbacatePay."""

import base64
from datetime import datetime, timedelta, timezone
import hashlib
import hmac
import time
from urllib.parse import parse_qs, urlsplit

from cryptography.fernet import Fernet
import pytest

from app import create_app
from app.config import Config
from app.extensions import db
from app.models import Guest, MercadoPagoAccount, Party, User
from app.services.crypto import decrypt_secret, encrypt_secret
from app.services.payments.mercadopago import (
    MercadoPagoOAuthService,
    verify_mercadopago_webhook_signature,
)

TINY_PNG_B64 = (
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk"
    "+A8AAQUBAScY42YAAAAASUVORK5CYII="
)


class _MockResponse:
    def __init__(self, status_code=200, json_data=None, text=""):
        self.status_code = status_code
        self._json_data = json_data if json_data is not None else {}
        self.text = text

    @property
    def ok(self):
        return 200 <= self.status_code < 300

    def raise_for_status(self):
        if not self.ok:
            raise RuntimeError(f"HTTP {self.status_code}")

    def json(self):
        return self._json_data


def _sign_mp_webhook(secret: str, data_id: str, x_request_id: str, ts: int) -> str:
    manifest = f"id:{data_id.lower()};request-id:{x_request_id};ts:{ts};"
    v1 = hmac.new(secret.encode("utf-8"), manifest.encode("utf-8"), hashlib.sha256).hexdigest()
    return f"ts={ts},v1={v1}"


@pytest.fixture()
def app_env(tmp_path, monkeypatch):
    fernet_key = Fernet.generate_key().decode("ascii")
    db_path = tmp_path / "test_qrpass.db"
    storage_dir = tmp_path / "storage"
    storage_dir.mkdir(parents=True, exist_ok=True)

    monkeypatch.setenv("TOKEN_ENCRYPTION_KEY", fernet_key)
    monkeypatch.setenv("PAYMENT_PROVIDER", "mercadopago")
    monkeypatch.setenv("MERCADOPAGO_CLIENT_ID", "123456789")
    monkeypatch.setenv("MERCADOPAGO_CLIENT_SECRET", "mp_secret_xyz")
    monkeypatch.setenv("MERCADOPAGO_REDIRECT_URI", "https://qrpass.test/integrations/mercadopago/callback")
    monkeypatch.setenv("MERCADOPAGO_WEBHOOK_SECRET", "wh_secret_mp_123")
    monkeypatch.setenv("ABACATE_API_KEY", "abacate_test_key")
    monkeypatch.setenv("ABACATE_WEBHOOK_SECRET", "abacate_wh_secret")

    class TestConfig(Config):
        TESTING = True
        WTF_CSRF_ENABLED = False
        SECRET_KEY = "test-flask-secret"
        SQLALCHEMY_DATABASE_URI = f"sqlite:///{db_path}"
        STORAGE_BASE_PATH = str(storage_dir)
        PARTY_LOGOS_SAVE_PATH = str(storage_dir / "party_logos")
        PAYMENT_QRCODES_SAVE_PATH = str(storage_dir / "payment_qrcodes")
        PAYMENT_PROVIDER = "mercadopago"
        MERCADOPAGO_CLIENT_ID = "123456789"
        MERCADOPAGO_CLIENT_SECRET = "mp_secret_xyz"
        MERCADOPAGO_REDIRECT_URI = "https://qrpass.test/integrations/mercadopago/callback"
        MERCADOPAGO_WEBHOOK_SECRET = "wh_secret_mp_123"
        MERCADOPAGO_PKCE_ENABLED = True
        MERCADOPAGO_TEST_MODE = False
        MERCADOPAGO_PLATFORM_FEE_PERCENT = 0.0
        TOKEN_ENCRYPTION_KEY = fernet_key
        ABACATE_API_KEY = "abacate_test_key"
        ABACATE_WEBHOOK_SECRET = "abacate_wh_secret"

    app = create_app(TestConfig)
    with app.app_context():
        db.create_all()
        yield app
        db.session.remove()
        db.drop_all()


@pytest.fixture()
def client(app_env):
    return app_env.test_client()


def _create_user(username, email, tax_id="52998224725", cellphone="11999999999"):
    u = User(username=username, email=email, tax_id=tax_id, cellphone=cellphone)
    u.set_password("StrongPass123!")
    db.session.add(u)
    db.session.commit()
    return u


def _login_client(client, email, password="StrongPass123!"):
    return client.post("/auth/login", data={"email": email, "password": password}, follow_redirects=False)


def _link_mp_account(user, mp_user_id="99887766", mp_email="seller@mp.test", expires_days=180):
    acc = MercadoPagoAccount(
        user_id=user.id,
        mp_user_id=mp_user_id,
        mp_email=mp_email,
        mp_nickname="SELLER_TEST",
        public_key="APP_USR-pub-123",
        access_token_encrypted=encrypt_secret("APP_USR-seller-access-token"),
        refresh_token_encrypted=encrypt_secret("TG-seller-refresh-token"),
        scope="offline_access payments write",
        live_mode=True,
        token_expires_at=datetime.now(timezone.utc) + timedelta(days=expires_days),
        is_active=True,
    )
    db.session.add(acc)
    db.session.commit()
    return acc


def _create_party(owner, name="Festa Neon", ticket_price=50.0, allow_public=True):
    p = Party(
        name=name,
        owner=owner,
        party_code="ABC123",
        share_code="SHARE123",
        shareable_link_id="publink123456789",
        ticket_price=ticket_price,
        allow_public_purchase=allow_public,
    )
    db.session.add(p)
    db.session.commit()
    return p


def test_crypto_roundtrip_and_tamper_detection(app_env):
    cipher = encrypt_secret("APP_USR-super-secret-token")
    assert cipher != "APP_USR-super-secret-token"
    assert decrypt_secret(cipher) == "APP_USR-super-secret-token"

    tampered = cipher[:-4] + ("A" if cipher[-4:] != "AAAA" else "BBBB")
    with pytest.raises(RuntimeError):
        decrypt_secret(tampered)


def test_oauth_connect_pkce_and_callback_security(app_env, client, monkeypatch):
    owner = _create_user("org1", "org1@test.com")
    other = _create_user("org2", "org2@test.com", tax_id="11144477735")
    _login_client(client, owner.email)

    resp = client.get("/integrations/mercadopago/connect?next=https://evil.com/phish")
    assert resp.status_code == 302
    loc = urlsplit(resp.headers["Location"])
    assert loc.netloc == "auth.mercadopago.com.br"
    qs = parse_qs(loc.query)
    assert qs["client_id"] == ["123456789"]
    assert qs["code_challenge_method"] == ["S256"]
    assert "code_challenge" in qs and len(qs["code_challenge"][0]) >= 43
    state = qs["state"][0]

    # State inválido é rejeitado
    with client.session_transaction() as sess:
        assert sess["mp_oauth"]["next"] == "/dashboard"  # open redirect bloqueado
    bad_cb = client.get("/integrations/mercadopago/callback?code=CODE_1&state=wrong-state", follow_redirects=True)
    assert b"Valida" in bad_cb.data

    # Novo connect válido
    resp2 = client.get("/integrations/mercadopago/connect?next=/dashboard")
    state2 = parse_qs(urlsplit(resp2.headers["Location"]).query)["state"][0]

    def fake_post(url, json=None, headers=None, timeout=None):
        assert url == "https://api.mercadopago.com/oauth/token"
        assert json["grant_type"] == "authorization_code"
        assert "code_verifier" in json
        return _MockResponse(200, {
            "access_token": "APP_USR-new-seller-token",
            "refresh_token": "TG-new-refresh",
            "user_id": 55443322,
            "public_key": "APP_USR-pub-5544",
            "expires_in": 15552000,
            "live_mode": True,
            "scope": "offline_access payments read " + " ".join(f"urn:mp:scope:{i}/read-write" for i in range(30)),
        })

    def fake_get(url, headers=None, timeout=None):
        assert url == "https://api.mercadopago.com/users/me"
        assert headers["Authorization"] == "Bearer APP_USR-new-seller-token"
        return _MockResponse(200, {"id": 55443322, "email": "seller55@mp.test", "nickname": "SELLER55"})

    monkeypatch.setattr("app.services.payments.mercadopago.requests.post", fake_post)
    monkeypatch.setattr("app.services.payments.mercadopago.requests.get", fake_get)

    ok_cb = client.get(f"/integrations/mercadopago/callback?code=AUTH_CODE_OK&state={state2}")
    assert ok_cb.status_code == 302

    acc = MercadoPagoAccount.query.filter_by(user_id=owner.id).first()
    assert acc is not None
    assert acc.mp_user_id == "55443322"
    assert acc.mp_email == "seller55@mp.test"
    assert decrypt_secret(acc.access_token_encrypted) == "APP_USR-new-seller-token"

    # Replay do mesmo code/state falha porque a sessão foi consumida
    replay_cb = client.get(f"/integrations/mercadopago/callback?code=AUTH_CODE_OK&state={state2}", follow_redirects=True)
    assert b"inv" in replay_cb.data.lower()

    # Outro usuário não pode vincular o mesmo mp_user_id
    client.get("/auth/logout")
    _login_client(client, other.email)
    resp3 = client.get("/integrations/mercadopago/connect")
    state3 = parse_qs(urlsplit(resp3.headers["Location"]).query)["state"][0]
    dup_cb = client.get(f"/integrations/mercadopago/callback?code=AUTH_CODE_2&state={state3}", follow_redirects=True)
    assert b"outro usu" in dup_cb.data.lower()
    assert MercadoPagoAccount.query.filter_by(user_id=other.id).first() is None


def test_oauth_token_auto_refresh_rotates_tokens(app_env, monkeypatch):
    owner = _create_user("org_refresh", "orgr@test.com")
    acc = _link_mp_account(owner, expires_days=2)  # < 7 dias => dispara refresh

    def fake_post(url, json=None, headers=None, timeout=None):
        assert json["grant_type"] == "refresh_token"
        assert json["refresh_token"] == "TG-seller-refresh-token"
        return _MockResponse(200, {
            "access_token": "APP_USR-refreshed-token",
            "refresh_token": "TG-rotated-refresh-token",
            "expires_in": 15552000,
        })

    monkeypatch.setattr("app.services.payments.mercadopago.requests.post", fake_post)
    token = MercadoPagoOAuthService.get_valid_access_token(acc)
    assert token == "APP_USR-refreshed-token"
    db.session.refresh(acc)
    assert decrypt_secret(acc.refresh_token_encrypted) == "TG-rotated-refresh-token"


def test_public_pix_flow_and_idor_protection(app_env, client, monkeypatch):
    owner = _create_user("owner_pub", "owner_pub@test.com")
    _link_mp_account(owner, mp_user_id="777111", mp_email="seller777@mp.test")
    party = _create_party(owner, ticket_price=45.0, allow_public=True)

    buyer = _create_user("buyer1", "buyer1@test.com", tax_id="11144477735")
    _login_client(client, buyer.email)

    captured = {}

    def fake_post(url, json=None, headers=None, timeout=None):
        captured["url"] = url
        captured["json"] = json
        captured["headers"] = headers
        return _MockResponse(201, {
            "id": 9876543210,
            "status": "pending",
            "point_of_interaction": {
                "transaction_data": {
                    "qr_code": "00020101021226830014br.gov.bcb.pix...",
                    "qr_code_base64": TINY_PNG_B64,
                    "ticket_url": "https://www.mercadopago.com.br/payments/9876543210/ticket?hash=abc",
                }
            },
        })

    monkeypatch.setattr("app.services.payments.mercadopago.requests.post", fake_post)

    resp = client.post(f"/buy_ticket/party/{party.id}", data={"guest_name": "Comprador Teste"})
    assert resp.status_code == 302
    assert "/show_ticket_payment/" in resp.headers["Location"]
    assert "9876543210" not in resp.headers["Location"]  # ID numérico nunca vaza na URL

    assert captured["json"]["payment_method_id"] == "pix"
    assert captured["json"]["transaction_amount"] == 45.0
    assert captured["headers"]["Authorization"] == "Bearer APP_USR-seller-access-token"
    assert "X-Idempotency-Key" in captured["headers"]

    guest = Guest.query.filter_by(party_id=party.id, purchased_by_user_id=buyer.id).first()
    assert guest.payment_provider == "mercadopago"
    assert guest.payment_charge_id == "9876543210"
    assert guest.payment_token is not None

    # IDOR: tentar acessar pelo ID numérico do Mercado Pago deve retornar 404
    assert client.get("/show_ticket_payment/9876543210").status_code == 404
    assert client.get("/payment/check_status/9876543210").status_code == 404

    # Acesso pelo payment_token funciona
    page = client.get(f"/show_ticket_payment/{guest.payment_token}")
    assert page.status_code == 200
    assert b"00020101021226830014br.gov.bcb.pix" in page.data


def test_self_payment_blocked(app_env, client):
    owner = _create_user("owner_self", "seller_self@mp.test")
    _link_mp_account(owner, mp_user_id="888222", mp_email="seller_self@mp.test")
    party = _create_party(owner, ticket_price=30.0, allow_public=True)

    _login_client(client, owner.email)
    resp = client.post(f"/buy_ticket/party/{party.id}", data={"guest_name": "Auto Compra"}, follow_redirects=True)
    assert resp.status_code == 200
    assert b"mesmo e-mail da conta Mercado Pago" in resp.data
    assert Guest.query.filter_by(party_id=party.id).count() == 0


def test_owner_invite_lazy_pix_flow(app_env, client, monkeypatch):
    owner = _create_user("owner_inv", "owner_inv@test.com")
    _link_mp_account(owner, mp_user_id="333444", mp_email="seller_inv@mp.test")
    party = _create_party(owner, ticket_price=80.0, allow_public=False)

    _login_client(client, owner.email)
    res_gen = client.post(
        f"/party/{party.id}/register_guest_for_payment",
        json={"guest_name_for_payment": "Convidado VIP"},
    )
    assert res_gen.status_code == 200
    payload = res_gen.get_json()
    assert payload["status"] == "success"
    guest = Guest.query.filter_by(party_id=party.id, name="Convidado VIP").first()
    assert guest.payment_charge_id is None  # Lazy Pix

    # Convidado anônimo abre o link
    client.get("/auth/logout")
    invite_path = urlsplit(payload["payment_link"]).path
    get_page = client.get(invite_path)
    assert get_page.status_code == 200
    assert b"Gerar Pix para pagamento" in get_page.data

    def fake_post(url, json=None, headers=None, timeout=None):
        assert json["payer"]["email"] == "vip@convidado.com"
        assert json["payer"]["identification"] == {"type": "CPF", "number": "52998224725"}
        return _MockResponse(201, {
            "id": 1122334455,
            "status": "pending",
            "point_of_interaction": {
                "transaction_data": {
                    "qr_code": "000201PIXVIP",
                    "qr_code_base64": TINY_PNG_B64,
                }
            },
        })

    monkeypatch.setattr("app.services.payments.mercadopago.requests.post", fake_post)
    post_page = client.post(
        invite_path,
        data={"payer_email": "vip@convidado.com", "payer_tax_id": "529.982.247-25"},
    )
    assert post_page.status_code == 302
    db.session.refresh(guest)
    assert guest.payment_charge_id == "1122334455"
    assert guest.payment_token in post_page.headers["Location"]


def test_webhook_signature_invariants_and_refund(app_env, client, monkeypatch):
    owner = _create_user("owner_wh", "owner_wh@test.com")
    _link_mp_account(owner, mp_user_id="999000", mp_email="seller_wh@mp.test")
    party = _create_party(owner, ticket_price=60.0, allow_public=True)

    guest = Guest(
        name="Maria Pagante",
        qr_hash="QRHASH_MARIA_123",
        party_id=party.id,
        added_by_user_id=owner.id,
        payment_status="pending",
        payment_provider="mercadopago",
        payment_charge_id="555666777",
        payment_token="tok_secret_maria_1234567890",
        purchase_price=60.0,
    )
    db.session.add(guest)
    db.session.commit()

    # 1) Assinatura ausente/inválida -> 401
    bad_res = client.post("/webhooks/mercadopago", json={"type": "payment", "data": {"id": "555666777"}})
    assert bad_res.status_code == 401

    # 2) Replay antigo (ts expirado) -> False
    assert not verify_mercadopago_webhook_signature(
        _sign_mp_webhook("wh_secret_mp_123", "555666777", "req-1", int(time.time()) - 1000),
        "req-1",
        "555666777",
        "wh_secret_mp_123",
        tolerance_seconds=300,
    )

    now_ts = int(time.time())
    sig = _sign_mp_webhook("wh_secret_mp_123", "555666777", "req-2", now_ts)

    # 3) Valor menor que o esperado -> rejeita (400) e mantém pending
    monkeypatch.setattr(
        "app.services.payments.mercadopago.requests.get",
        lambda *a, **kw: _MockResponse(200, {
            "id": 555666777,
            "status": "approved",
            "payment_method_id": "pix",
            "currency_id": "BRL",
            "transaction_amount": 10.0,
            "external_reference": "QRHASH_MARIA_123",
            "collector_id": 999000,
            "live_mode": True,
        }),
    )
    underpaid = client.post(
        "/webhooks/mercadopago?data.id=555666777",
        headers={"x-signature": sig, "x-request-id": "req-2"},
        json={"type": "payment", "action": "payment.updated", "data": {"id": "555666777"}},
    )
    assert underpaid.status_code == 400
    db.session.refresh(guest)
    assert guest.payment_status == "pending"

    # 4) Pagamento válido -> marca paid
    monkeypatch.setattr(
        "app.services.payments.mercadopago.requests.get",
        lambda *a, **kw: _MockResponse(200, {
            "id": 555666777,
            "status": "approved",
            "payment_method_id": "pix",
            "currency_id": "BRL",
            "transaction_amount": 60.0,
            "external_reference": "QRHASH_MARIA_123",
            "collector_id": 999000,
            "live_mode": True,
        }),
    )
    paid_res = client.post(
        "/webhooks/mercadopago?data.id=555666777",
        headers={"x-signature": sig, "x-request-id": "req-2"},
        json={"type": "payment", "action": "payment.updated", "data": {"id": "555666777"}},
    )
    assert paid_res.status_code == 200
    db.session.refresh(guest)
    assert guest.payment_status == "paid"

    # 5) Estorno (refunded) rebaixa o ingresso e bloqueia entrada no scanner
    monkeypatch.setattr(
        "app.services.payments.mercadopago.requests.get",
        lambda *a, **kw: _MockResponse(200, {
            "id": 555666777,
            "status": "refunded",
            "payment_method_id": "pix",
            "currency_id": "BRL",
            "transaction_amount": 60.0,
            "external_reference": "QRHASH_MARIA_123",
            "collector_id": 999000,
            "live_mode": True,
        }),
    )
    ref_res = client.post(
        "/webhooks/mercadopago?data.id=555666777",
        headers={"x-signature": sig, "x-request-id": "req-2"},
        json={"type": "payment", "action": "payment.updated", "data": {"id": "555666777"}},
    )
    assert ref_res.status_code == 200
    db.session.refresh(guest)
    assert guest.payment_status == "refunded"

    _login_client(client, owner.email)
    scan_res = client.post(f"/party/api/{party.id}/guests/{guest.qr_hash}/enter")
    assert scan_res.status_code == 403

    # 6) mp-connect deauthorized desativa conta OAuth
    sig_conn = _sign_mp_webhook("wh_secret_mp_123", "999000", "req-3", now_ts)
    deauth_res = client.post(
        "/webhooks/mercadopago?data.id=999000",
        headers={"x-signature": sig_conn, "x-request-id": "req-3"},
        json={"type": "mp-connect", "action": "application.deauthorized", "user_id": 999000, "data": {"id": "999000"}},
    )
    assert deauth_res.status_code == 200
    db.session.refresh(owner.mp_account)
    assert owner.mp_account.is_active is False


def test_abacatepay_legacy_coexistence(app_env, client, monkeypatch):
    owner = _create_user("owner_ab", "owner_ab@test.com")
    party = _create_party(owner, ticket_price=25.0, allow_public=True)

    legacy_guest = Guest(
        name="Legado Abacate",
        qr_hash="QR_LEGACY_AB_1",
        party_id=party.id,
        added_by_user_id=owner.id,
        payment_status="pending",
        payment_provider="abacatepay",
        payment_charge_id="pix_char_legacy_123",
        purchase_price=25.0,
    )
    db.session.add(legacy_guest)
    db.session.commit()

    monkeypatch.setattr(
        "app.services.payments.abacatepay.requests.get",
        lambda *a, **kw: _MockResponse(200, {"data": {"status": "PAID", "amount": 2500}}),
    )

    # Cobrança legada AbacatePay continua acessível via polling e webhook mesmo com PAYMENT_PROVIDER=mercadopago
    res = client.get("/payment/check_status/pix_char_legacy_123")
    assert res.status_code == 200
    assert res.get_json()["status"] == "PAID"
    db.session.refresh(legacy_guest)
    assert legacy_guest.payment_status == "paid"


def test_free_guest_checkin_allowed_in_paid_party(app_env, client):
    owner = _create_user("owner_free", "owner_free@test.com")
    party = _create_party(owner, ticket_price=50.0, allow_public=True)
    _login_client(client, owner.email)

    add_res = client.post(f"/party/api/{party.id}/guests", json={"name": "VIP Cortesia"})
    assert add_res.status_code == 201
    qr_hash = add_res.get_json()["qr_hash"]

    # Check-in manual pelo painel funciona
    toggle_res = client.put(f"/party/api/{party.id}/guests/{qr_hash}/toggle_entry")
    assert toggle_res.status_code == 200
    assert toggle_res.get_json()["entered"] is True

    # Desmarca e testa pelo scanner
    client.put(f"/party/api/{party.id}/guests/{qr_hash}/toggle_entry")
    scan_res = client.post(f"/party/api/{party.id}/guests/{qr_hash}/enter")
    assert scan_res.status_code == 200
    assert scan_res.get_json()["entered"] is True


def test_mp_connect_does_not_trust_unsigned_body_user_id(app_env, client):
    owner = _create_user("owner_conn", "owner_conn@test.com")
    acc = _link_mp_account(owner, mp_user_id="111222", mp_email="conn@mp.test")

    now_ts = int(time.time())
    sig = _sign_mp_webhook("wh_secret_mp_123", "111222", "req-conn", now_ts)

    # data.id assinado = 111222, mas o corpo (não assinado) aponta para outra conta.
    res = client.post(
        "/webhooks/mercadopago?data.id=111222",
        headers={"x-signature": sig, "x-request-id": "req-conn"},
        json={
            "type": "mp-connect",
            "action": "application.deauthorized",
            "user_id": 999999,
            "data": {"id": "999999"},
        },
    )
    assert res.status_code == 200
    db.session.refresh(acc)
    assert acc.is_active is True


def test_abacatepay_webhook_uses_authoritative_provider_amount(app_env, client, monkeypatch):
    owner = _create_user("owner_ab2", "owner_ab2@test.com")
    party = _create_party(owner, ticket_price=25.0, allow_public=True)
    guest = Guest(
        name="Abacate Curto",
        qr_hash="QR_AB_SHORT_1",
        party_id=party.id,
        added_by_user_id=owner.id,
        payment_status="pending",
        payment_provider="abacatepay",
        payment_charge_id="pix_short_123",
        purchase_price=25.0,
    )
    db.session.add(guest)
    db.session.commit()

    # Provedor (autoritativo) informa R$ 1,00, embora o corpo não assinado diga R$ 25,00.
    monkeypatch.setattr(
        "app.services.payments.abacatepay.requests.get",
        lambda *a, **kw: _MockResponse(200, {"data": {"status": "PAID", "amount": 100}}),
    )

    res = client.post(
        "/webhooks/abacatepay?secret=abacate_wh_secret",
        json={"event": "pix_qr_code.paid", "data": {"id": "pix_short_123", "amount": 2500}},
    )
    assert res.status_code == 400
    db.session.refresh(guest)
    assert guest.payment_status == "pending"


def test_sliding_window_rate_limiter_blocks_excess():
    from app.services.ratelimit import SlidingWindowRateLimiter

    limiter = SlidingWindowRateLimiter(max_events=2, window_seconds=60)
    assert limiter.is_allowed("client-a") is True
    assert limiter.is_allowed("client-a") is True
    assert limiter.is_allowed("client-a") is False
    assert limiter.is_allowed("client-b") is True


def test_security_headers_and_no_store_on_sensitive_routes(app_env, client):
    res = client.get("/", base_url="https://qrpass.test")
    assert res.headers["X-Content-Type-Options"] == "nosniff"
    assert res.headers["X-Frame-Options"] == "DENY"
    assert res.headers["Cross-Origin-Opener-Policy"] == "same-origin"
    assert "max-age=31536000" in res.headers.get("Strict-Transport-Security", "")

    res2 = client.get("/payment/check_status/unknown-token", base_url="https://qrpass.test")
    assert res2.headers["Cache-Control"].startswith("no-store")
