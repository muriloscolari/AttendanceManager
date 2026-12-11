import base64
import io

import pytest
from fastapi.testclient import TestClient
from PIL import Image

from app.invite_renderer import ALLOWED_FONTS
from app.main import app

TEST_TOKEN = "test-token"  # noqa: S105

client = TestClient(app, headers={"X-Internal-Token": TEST_TOKEN})


@pytest.fixture(autouse=True)
def _configured_internal_token(monkeypatch):
    """Every render test authenticates as the API would."""
    monkeypatch.setenv("MEDIA_INTERNAL_TOKEN", TEST_TOKEN)


def test_healthz():
    r = client.get("/healthz")
    assert r.status_code == 200
    assert r.json() == {"status": "ok"}


@pytest.mark.parametrize("font_name", sorted(ALLOWED_FONTS))
def test_render_invite_all_allowed_fonts(font_name: str):
    r = client.post(
        "/render/invite",
        json={
            "qr_data": "ABC123HASH",
            "guest_name": "Convidado Teste Acentuação",
            "party_name": "Festa de Lançamento",
            "font_name": font_name,
        },
    )
    assert r.status_code == 200
    assert r.headers["content-type"] == "image/png"
    assert r.content.startswith(b"\x89PNG\r\n\x1a\n")
    img = Image.open(io.BytesIO(r.content))
    assert img.width == 680
    assert img.height > 400


def test_render_invite_with_logo():
    logo = Image.new("RGB", (200, 100), (16, 185, 129))
    buf = io.BytesIO()
    logo.save(buf, format="PNG")
    logo_b64 = base64.b64encode(buf.getvalue()).decode("ascii")

    r = client.post(
        "/render/invite",
        json={
            "qr_data": "LOGO_HASH",
            "guest_name": "Maria Silva",
            "party_name": "Festa Verde",
            "font_name": "Montserrat-Regular",
            "logo_base64": logo_b64,
        },
    )
    assert r.status_code == 200
    img = Image.open(io.BytesIO(r.content))
    assert img.width == 680
    assert img.height > 700


def test_render_invite_rejects_invalid_font():
    r = client.post(
        "/render/invite",
        json={
            "qr_data": "HASH",
            "guest_name": "Ana",
            "party_name": "Festa",
            "font_name": "../../etc/passwd",
        },
    )
    assert r.status_code == 422


def test_render_pdf_empty_and_populated():
    base_stats = {
        "total_invited": 0,
        "total_paid_tickets": 0,
        "entered_count": 0,
        "not_entered_count": 0,
        "percentage_entered": 0.0,
        "total_revenue": 0.0,
    }
    r_empty = client.post(
        "/render/pdf",
        json={"party_name": "Evento Vazio", "stats": base_stats, "guests": []},
    )
    assert r_empty.status_code == 200
    assert r_empty.headers["content-type"] == "application/pdf"
    assert r_empty.content.startswith(b"%PDF-")

    populated_stats = {
        "total_invited": 2,
        "total_paid_tickets": 1,
        "entered_count": 1,
        "not_entered_count": 1,
        "percentage_entered": 50.0,
        "total_revenue": 50.0,
    }
    r_pop = client.post(
        "/render/pdf",
        json={
            "party_name": "Festa São João",
            "stats": populated_stats,
            "guests": [
                {
                    "name": "José da Silva",
                    "payment_status": "paid",
                    "purchase_price": 50.0,
                    "purchased_by": "jose",
                    "entered": True,
                    "check_in_time": "03/12/2026 21:30:00",
                    "added_by": "admin",
                },
                {
                    "name": "Maria",
                    "payment_status": "not_applicable",
                    "purchase_price": 0.0,
                    "purchased_by": None,
                    "entered": False,
                    "check_in_time": "N/A",
                    "added_by": "admin",
                },
            ],
        },
    )
    assert r_pop.status_code == 200
    assert r_pop.content.startswith(b"%PDF-")


def test_internal_token_enforced_when_configured(monkeypatch):
    monkeypatch.setenv("MEDIA_INTERNAL_TOKEN", "super-secret")
    r_fail = client.post(
        "/render/invite",
        json={"qr_data": "H", "guest_name": "A", "party_name": "B"},
    )
    assert r_fail.status_code == 401

    r_ok = client.post(
        "/render/invite",
        headers={"X-Internal-Token": "super-secret"},
        json={"qr_data": "H", "guest_name": "A", "party_name": "B"},
    )
    assert r_ok.status_code == 200


def test_render_fails_closed_without_configured_token(monkeypatch):
    monkeypatch.delenv("MEDIA_INTERNAL_TOKEN", raising=False)
    for path in ("/render/invite", "/render/pdf"):
        r = client.post(
            path,
            headers={"X-Internal-Token": "anything"},
            json={"qr_data": "H", "guest_name": "A", "party_name": "B"},
        )
        assert r.status_code == 503, path


def test_render_invite_with_ticket_label():
    r_plain = client.post(
        "/render/invite",
        json={
            "qr_data": "TIER_HASH",
            "guest_name": "Carlos Silva",
            "party_name": "Festival",
            "font_name": "Montserrat-Regular",
        },
    )
    r_badge = client.post(
        "/render/invite",
        json={
            "qr_data": "TIER_HASH",
            "guest_name": "Carlos Silva",
            "party_name": "Festival",
            "font_name": "Montserrat-Regular",
            "ticket_label": "VIP · 1º Lote",
        },
    )
    assert r_plain.status_code == 200
    assert r_badge.status_code == 200
    img_plain = Image.open(io.BytesIO(r_plain.content))
    img_badge = Image.open(io.BytesIO(r_badge.content))
    assert img_badge.height > img_plain.height


def test_render_pdf_with_ticket_tiers():
    stats = {
        "total_invited": 1,
        "total_paid_tickets": 1,
        "entered_count": 0,
        "not_entered_count": 1,
        "percentage_entered": 0.0,
        "total_revenue": 120.0,
    }
    r = client.post(
        "/render/pdf",
        json={
            "party_name": "Festa Lotes",
            "stats": stats,
            "guests": [
                {
                    "name": "Fernanda Lima",
                    "payment_status": "paid",
                    "purchase_price": 120.0,
                    "purchased_by": "fernanda",
                    "entered": False,
                    "check_in_time": "N/A",
                    "added_by": "admin",
                    "ticket_tier": "VIP Backstage",
                }
            ],
        },
    )
    assert r.status_code == 200
    assert r.content.startswith(b"%PDF-")


def test_render_pdf_concurrent_thread_safe():
    from concurrent.futures import ThreadPoolExecutor

    def render_one(idx: int) -> bytes:
        entered = 10 + idx
        not_entered = 20 + idx
        r = client.post(
            "/render/pdf",
            json={
                "party_name": f"Evento Concorrente {idx}",
                "stats": {
                    "total_invited": entered + not_entered,
                    "total_paid_tickets": entered + not_entered,
                    "entered_count": entered,
                    "not_entered_count": not_entered,
                    "percentage_entered": round(100.0 * entered / (entered + not_entered), 1),
                    "total_revenue": 100.0 * idx,
                },
                "guests": [],
            },
        )
        assert r.status_code == 200
        assert r.content.startswith(b"%PDF-")
        return r.content

    with ThreadPoolExecutor(max_workers=8) as pool:
        results = list(pool.map(render_one, range(12)))
    assert len(results) == 12


def test_convert_heic_image():
    import base64
    from io import BytesIO

    from PIL import Image
    from pillow_heif import register_heif_opener

    register_heif_opener()
    buf = BytesIO()
    Image.new("RGB", (64, 48), color=(30, 144, 255)).save(buf, format="HEIF")
    b64 = base64.b64encode(buf.getvalue()).decode("ascii")

    r = client.post("/convert/image", json={"image_base64": b64})
    assert r.status_code == 200
    assert r.headers["content-type"] in ("image/jpeg", "image/png")
    with Image.open(BytesIO(r.content)) as out:
        assert out.size == (64, 48)


def test_rejects_disallowed_image_formats():
    tiff_buf = io.BytesIO()
    Image.new("RGB", (32, 32), color=(255, 0, 0)).save(tiff_buf, format="TIFF")
    tiff_b64 = base64.b64encode(tiff_buf.getvalue()).decode("ascii")

    r_conv = client.post("/convert/image", json={"image_base64": tiff_b64})
    assert r_conv.status_code == 400

    r_inv = client.post(
        "/render/invite",
        json={
            "qr_data": "TIFF_HASH",
            "guest_name": "Teste",
            "party_name": "Festa",
            "logo_base64": tiff_b64,
        },
    )
    assert r_inv.status_code == 400

    eps_b64 = base64.b64encode(b"%!PS-Adobe-3.0 EPSF-3.0\n%%BoundingBox: 0 0 10 10\n").decode("ascii")
    r_eps = client.post("/convert/image", json={"image_base64": eps_b64})
    assert r_eps.status_code == 400
