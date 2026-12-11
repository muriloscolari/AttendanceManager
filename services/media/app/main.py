import base64
import hmac
import io
import os
from typing import Annotated

from fastapi import Depends, FastAPI, Header, HTTPException, Response
from PIL import Image, ImageOps
from pillow_heif import register_heif_opener
from pydantic import BaseModel, Field, field_validator

from app.invite_renderer import ALLOWED_FONTS, render_invite_png
from app.pdf_renderer import render_event_pdf

register_heif_opener()
Image.MAX_IMAGE_PIXELS = 25_000_000
ALLOWED_CONVERT_FORMATS = ("HEIF", "PNG", "JPEG", "WEBP", "GIF")

app = FastAPI(title="Entriq Media Service", version="1.0.0")


def verify_internal_token(x_internal_token: Annotated[str | None, Header()] = None) -> None:
    # Fail closed: without a configured token the service refuses to render,
    # instead of silently accepting any caller.
    expected = os.environ.get("MEDIA_INTERNAL_TOKEN", "").strip()
    if not expected:
        raise HTTPException(
            status_code=503,
            detail="MEDIA_INTERNAL_TOKEN not configured on the media service",
        )
    if not x_internal_token or not hmac.compare_digest(x_internal_token, expected):
        raise HTTPException(status_code=401, detail="Unauthorized internal caller")


class RenderInviteRequest(BaseModel):
    qr_data: str = Field(..., min_length=1, max_length=256)
    guest_name: str = Field(..., min_length=1, max_length=100)
    party_name: str = Field(..., min_length=1, max_length=120)
    font_name: str = "Montserrat-Regular"
    ticket_label: str | None = Field(default=None, max_length=120)
    logo_base64: str | None = Field(default=None, max_length=14_000_000)

    @field_validator("font_name")
    @classmethod
    def validate_font(cls, value: str) -> str:
        if value not in ALLOWED_FONTS:
            raise ValueError(f"Fonte inválida: {value}")
        return value


class StatsPayload(BaseModel):
    total_invited: int = Field(ge=0)
    total_paid_tickets: int = Field(ge=0)
    entered_count: int = Field(ge=0)
    not_entered_count: int = Field(ge=0)
    percentage_entered: float = Field(ge=0.0)
    total_revenue: float = Field(ge=0.0)


class GuestRowPayload(BaseModel):
    name: str = Field(..., max_length=200)
    payment_status: str = Field(..., max_length=64)
    purchase_price: float | None = None
    purchased_by: str | None = Field(default=None, max_length=200)
    entered: bool
    check_in_time: str = Field(default="N/A", max_length=64)
    added_by: str | None = Field(default=None, max_length=200)
    ticket_tier: str | None = Field(default=None, max_length=120)


class RenderPDFRequest(BaseModel):
    party_name: str = Field(..., min_length=1, max_length=120)
    stats: StatsPayload
    guests: list[GuestRowPayload] = Field(default_factory=list, max_length=20_000)


class ConvertImageRequest(BaseModel):
    image_base64: str = Field(..., min_length=1, max_length=14_000_000)


@app.get("/healthz")
def healthz() -> dict[str, str]:
    return {"status": "ok"}


@app.post("/render/invite", dependencies=[Depends(verify_internal_token)])
def render_invite(payload: RenderInviteRequest) -> Response:
    logo_bytes: bytes | None = None
    if payload.logo_base64:
        try:
            logo_bytes = base64.b64decode(payload.logo_base64, validate=True)
        except Exception as exc:
            raise HTTPException(status_code=400, detail="logo_base64 inválido") from exc

    try:
        png_bytes = render_invite_png(
            qr_data=payload.qr_data,
            guest_name=payload.guest_name,
            party_name=payload.party_name,
            font_name=payload.font_name,
            logo_bytes=logo_bytes,
            ticket_label=payload.ticket_label,
        )
    except Exception as exc:
        raise HTTPException(status_code=400, detail="Falha ao processar imagem de convite") from exc

    return Response(content=png_bytes, media_type="image/png")


@app.post("/render/pdf", dependencies=[Depends(verify_internal_token)])
def render_pdf(payload: RenderPDFRequest) -> Response:
    pdf_bytes = render_event_pdf(
        party_name=payload.party_name,
        stats=payload.stats.model_dump(),
        guests=[g.model_dump() for g in payload.guests],
    )
    return Response(content=pdf_bytes, media_type="application/pdf")


@app.post("/convert/image", dependencies=[Depends(verify_internal_token)])
def convert_image(payload: ConvertImageRequest) -> Response:
    try:
        raw = base64.b64decode(payload.image_base64, validate=True)
    except Exception as exc:
        raise HTTPException(status_code=400, detail="image_base64 inválido") from exc

    try:
        with Image.open(io.BytesIO(raw), formats=ALLOWED_CONVERT_FORMATS) as img:
            img = ImageOps.exif_transpose(img)
            img.thumbnail((1200, 1200), Image.Resampling.LANCZOS)
            out = io.BytesIO()
            if img.mode in ("RGBA", "LA") or ("transparency" in img.info):
                img.convert("RGBA").save(out, format="PNG", optimize=True)
                return Response(content=out.getvalue(), media_type="image/png")
            img.convert("RGB").save(out, format="JPEG", quality=85, optimize=True)
            return Response(content=out.getvalue(), media_type="image/jpeg")
    except Exception as exc:
        raise HTTPException(status_code=400, detail="Falha ao converter imagem") from exc
