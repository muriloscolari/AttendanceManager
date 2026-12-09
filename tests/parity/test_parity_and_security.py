import os
import re
import uuid
from concurrent.futures import ThreadPoolExecutor

import httpx
import pytest

BASE_URL = os.environ.get("BASE_URL", "http://127.0.0.1:5050").rstrip("/")


def extract_csrf_token(html: str) -> str | None:
    match = re.search(r'name=["\']csrf_token["\'][^>]*value=["\']([^"\']+)["\']', html)
    if match:
        return match.group(1)
    match = re.search(r'value=["\']([^"\']+)["\'][^>]*name=["\']csrf_token["\']', html)
    if match:
        return match.group(1)
    match = re.search(r'name=["\']csrf-token["\'][^>]*content=["\']([^"\']+)["\']', html)
    if match:
        return match.group(1)
    return None


def unique_suffix() -> str:
    return uuid.uuid4().hex[:10]


def signup_and_login(client: httpx.Client, prefix: str = "user") -> dict:
    suffix = unique_suffix()
    username = f"{prefix}_{suffix}"
    email = f"{prefix}_{suffix}@example.com"
    password = "StrongPassword123!"

    r = client.get(f"{BASE_URL}/auth/signup")
    assert r.status_code == 200
    csrf = extract_csrf_token(r.text)

    data = {"username": username, "email": email, "password": password}
    if csrf:
        data["csrf_token"] = csrf

    r = client.post(f"{BASE_URL}/auth/signup", data=data, follow_redirects=True)
    assert r.status_code == 200
    assert "/dashboard" in str(r.url) or "/quickstart" in str(r.url)
    return {"username": username, "email": email, "password": password}


def get_dashboard_csrf(client: httpx.Client) -> str | None:
    r = client.get(f"{BASE_URL}/dashboard?manual=1", follow_redirects=True)
    assert r.status_code == 200
    return extract_csrf_token(r.text)


def create_party(client: httpx.Client, party_name: str) -> int:
    csrf = get_dashboard_csrf(client)
    data = {"party_name": party_name}
    if csrf:
        data["csrf_token"] = csrf
    r = client.post(f"{BASE_URL}/party/create", data=data, follow_redirects=False)
    assert r.status_code in (302, 303)
    loc = r.headers.get("location", "")
    match = re.search(r"/party/(\d+)", loc)
    assert match, f"Expected redirect to /party/<id>, got {loc}"
    return int(match.group(1))


class TestSecurityHeaders:
    def test_security_headers_present(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            r = client.get("/")
            assert r.status_code == 200
            assert r.headers.get("x-content-type-options") == "nosniff"
            assert r.headers.get("x-frame-options") == "DENY"
            assert r.headers.get("referrer-policy") == "strict-origin-when-cross-origin"
            assert "camera=(self)" in r.headers.get("permissions-policy", "")
            csp = r.headers.get("content-security-policy", "")
            assert "default-src 'self'" in csp
            assert "frame-ancestors 'none'" in csp
            assert "object-src 'none'" in csp


class TestAuthAndOpenRedirect:
    def test_unauthenticated_dashboard_redirects(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            r = client.get("/dashboard", follow_redirects=False)
            assert r.status_code in (302, 303)
            assert "/auth/login" in r.headers.get("location", "")

    def test_open_redirect_blocked_on_login(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            user = signup_and_login(client, "redir")

        for malicious in ["https://evil.com", "//evil.com", "/\\evil.com", "http://evil.com/phish"]:
            with httpx.Client(base_url=BASE_URL, timeout=10.0) as login_client:
                r_get = login_client.get("/auth/login")
                csrf = extract_csrf_token(r_get.text)
                data = {"email": user["email"], "password": user["password"]}
                if csrf:
                    data["csrf_token"] = csrf

                r = login_client.post(
                    "/auth/login",
                    params={"next": malicious},
                    data=data,
                    follow_redirects=False,
                )
                assert r.status_code in (302, 303)
                loc = r.headers.get("location", "")
                assert "evil.com" not in loc, f"Open redirect leaked for {malicious}: {loc}"
                assert "/dashboard" in loc

    def test_csrf_required_on_form_post(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            signup_and_login(client, "csrf")
            r = client.post("/party/create", data={"party_name": "Sem CSRF"}, follow_redirects=False)
            assert r.status_code == 400


class TestPathTraversalAndAllowlists:
    @pytest.mark.parametrize(
        "path",
        [
            "/persistent/payment_qrcodes/secret.png",
            "/persistent/party_logos/../secret.png",
            "/persistent/party_logos/..\\secret.png",
            "/persistent/party_logos/test.txt",
            "/persistent/etc/passwd",
        ],
    )
    def test_persistent_file_blocks_traversal_and_non_logos(self, path: str):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            r = client.get(path)
            assert r.status_code == 404


class TestPartyGuestsCheckinAndExports:
    def test_authorization_isolation_between_users(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client_a, httpx.Client(
            base_url=BASE_URL, timeout=10.0
        ) as client_b:
            signup_and_login(client_a, "owner")
            signup_and_login(client_b, "stranger")

            party_id = create_party(client_a, f"Festa Privada {unique_suffix()}")

            r = client_b.get(f"/party/{party_id}")
            assert r.status_code == 403

            r_stats = client_b.get(f"/party/api/{party_id}/stats")
            assert r_stats.status_code == 403

    def test_guest_crud_csv_injection_pdf_and_invite_preview(self):
        with httpx.Client(base_url=BASE_URL, timeout=20.0) as client:
            signup_and_login(client, "host")
            party_id = create_party(client, f"Festa Completa {unique_suffix()}")

            r_mgr = client.get(f"/party/{party_id}")
            assert r_mgr.status_code == 200
            csrf = extract_csrf_token(r_mgr.text)
            headers = {"X-CSRFToken": csrf} if csrf else {}

            # Create guests including CSV injection payload
            evil_name = "=CMD('calc')"
            r_add = client.post(
                f"/party/api/{party_id}/guests",
                json={"name": evil_name},
                headers=headers,
            )
            assert r_add.status_code == 201
            guest = r_add.json()
            qr_hash = guest["qr_hash"]
            assert guest["name"] == evil_name
            assert guest["entered"] is False

            # List guests
            r_list = client.get(f"/party/api/{party_id}/guests", params={"search": "CMD"})
            assert r_list.status_code == 200
            body = r_list.json()
            assert len(body["guests"]) == 1
            assert body["pagination"]["total_items"] == 1

            # CSV export neutralizes formula injection
            r_csv = client.get(f"/party/api/{party_id}/export/csv")
            assert r_csv.status_code == 200
            assert "text/csv" in r_csv.headers.get("content-type", "")
            assert "'=CMD('calc')" in r_csv.text

            # Font allowlist
            r_bad_font = client.post(
                f"/party/api/{party_id}/font_selection",
                json={"font_name": "../../etc/passwd"},
                headers=headers,
            )
            assert r_bad_font.status_code == 400

            r_good_font = client.post(
                f"/party/api/{party_id}/font_selection",
                json={"font_name": "Cinzel-Regular"},
                headers=headers,
            )
            assert r_good_font.status_code == 200

            # Invite preview returns PNG
            r_prev = client.get(f"/party/api/{party_id}/preview_invite")
            assert r_prev.status_code == 200
            assert r_prev.headers.get("content-type") == "image/png"
            assert r_prev.content.startswith(b"\x89PNG\r\n\x1a\n")

            # Guest QR endpoint returns PNG
            r_qr = client.get(f"/party/qr/{qr_hash}.png")
            assert r_qr.status_code == 200
            assert r_qr.headers.get("content-type") == "image/png"
            assert r_qr.content.startswith(b"\x89PNG\r\n\x1a\n")

            # PDF export returns valid PDF
            r_pdf = client.get(f"/party/api/{party_id}/export/pdf")
            assert r_pdf.status_code == 200
            assert "application/pdf" in r_pdf.headers.get("content-type", "")
            assert r_pdf.content.startswith(b"%PDF-")

    def test_atomic_checkin_and_unauthorized_scanner(self):
        with httpx.Client(base_url=BASE_URL, timeout=15.0) as host_client, httpx.Client(
            base_url=BASE_URL, timeout=15.0
        ) as anon_client:
            signup_and_login(host_client, "checkin")
            party_id = create_party(host_client, f"Festa Checkin {unique_suffix()}")

            r_mgr = host_client.get(f"/party/{party_id}")
            csrf = extract_csrf_token(r_mgr.text)
            headers = {"X-CSRFToken": csrf} if csrf else {}

            r_add = host_client.post(
                f"/party/api/{party_id}/guests",
                json={"name": "Convidado Concorrente"},
                headers=headers,
            )
            assert r_add.status_code == 201
            qr_hash = r_add.json()["qr_hash"]

            # Unauthorized check-in must fail with 401 (with valid CSRF token)
            anon_scanner = anon_client.get("/scanner")
            anon_csrf = extract_csrf_token(anon_scanner.text)
            anon_headers = {"X-CSRFToken": anon_csrf} if anon_csrf else {}
            r_unauth = anon_client.post(
                f"/party/api/{party_id}/guests/{qr_hash}/enter",
                headers=anon_headers,
            )
            assert r_unauth.status_code == 401

            # Concurrent check-ins: at most 1 new entry
            def do_enter(_):
                return host_client.post(
                    f"/party/api/{party_id}/guests/{qr_hash}/enter",
                    headers=headers,
                )

            with ThreadPoolExecutor(max_workers=8) as pool:
                responses = list(pool.map(do_enter, range(8)))

            assert all(r.status_code == 200 for r in responses)
            new_entries = [r.json() for r in responses if r.json().get("is_new_entry") is True]
            assert len(new_entries) == 1, f"Expected exactly 1 new entry, got {len(new_entries)}"


class TestWebhookSecurity:
    def test_webhook_rejects_unauthenticated_requests(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            r = client.post(
                "/webhooks/abacatepay",
                json={"event": "pix_qr_code.paid", "data": {"id": "pix_123", "amount": 5000}},
            )
            assert r.status_code == 401

    def test_mercadopago_webhook_rejects_missing_or_invalid_signature(self):
        with httpx.Client(base_url=BASE_URL, timeout=10.0) as client:
            r = client.post(
                "/webhooks/mercadopago",
                json={"type": "payment", "data": {"id": "123456"}},
            )
            assert r.status_code == 401

            r2 = client.post(
                "/webhooks/mercadopago?data.id=123456",
                headers={"x-signature": "ts=1700000000,v1=deadbeef", "x-request-id": "req-1"},
                json={"type": "payment", "data": {"id": "123456"}},
            )
            assert r2.status_code == 401

    def test_free_guest_can_check_in_on_paid_party(self):
        with httpx.Client(base_url=BASE_URL, timeout=15.0) as client:
            signup_and_login(client, "paid_host")
            pid = create_party(client, "Evento Pago Com Lista Free")

            pm = client.get(f"{BASE_URL}/party/{pid}")
            assert pm.status_code == 200
            csrf = extract_csrf_token(pm.text)
            headers = {"X-CSRFToken": csrf} if csrf else {}

            # Set ticket price > 0 without public purchase (owner-added free guest)
            r = client.post(
                f"{BASE_URL}/party/{pid}/update_details",
                json={"party_name": "Evento Pago Com Lista Free", "ticket_price": "50.00", "allow_public_purchase": False},
                headers=headers,
            )
            assert r.status_code == 200 and r.json()["success"] is True

            # Add free guest (payment_status = not_applicable)
            r = client.post(
                f"{BASE_URL}/party/api/{pid}/guests",
                json={"name": "Convidado VIP"},
                headers=headers,
            )
            assert r.status_code in (200, 201)
            qr_hash = r.json()["qr_hash"]

            # Check-in must succeed even though ticket_price > 0
            r = client.post(
                f"{BASE_URL}/party/api/{pid}/guests/{qr_hash}/enter",
                headers=headers,
            )
            assert r.status_code == 200
            assert r.json()["is_new_entry"] is True
            assert r.json()["entered"] is True
