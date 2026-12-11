import colorsys
import io
from pathlib import Path

import qrcode
from PIL import Image, ImageDraw, ImageFont, ImageOps

from .branding import APP_NAME

# Defense in depth: o API já valida/redimensiona logos, mas o serviço de mídia
# também recusa imagens que tentariam esgotar memória (decompression bombs)
# e restringe os formatos aceitos pelo Pillow.
Image.MAX_IMAGE_PIXELS = 25_000_000
ALLOWED_LOGO_FORMATS = ("PNG", "JPEG", "WEBP", "GIF")

ALLOWED_FONTS = frozenset({
    "Birthstone-Regular",
    "Ephesis-Regular",
    "Montserrat-Regular",
    "Radley-Regular",
    "BebasNeue-Regular",
    "Cinzel-Regular",
    "JosefinSans-Regular",
})

FONTS_DIR = Path(__file__).resolve().parent.parent / "fonts"


def get_vibrant_colors(pil_img: Image.Image, num_colors: int = 2) -> list[tuple[int, int, int]]:
    img = pil_img.copy().convert("RGBA")
    img.thumbnail((100, 100))
    all_colors = img.getcolors(img.size[0] * img.size[1])
    if not all_colors:
        return []
    vibrant_candidates = []
    total_pixels = img.size[0] * img.size[1]
    for count, rgba in all_colors:
        r, g, b, a = rgba
        if a < 128:
            continue
        _, s, v = colorsys.rgb_to_hsv(r / 255.0, g / 255.0, b / 255.0)
        if s > 0.35 and 0.3 < v < 0.95:
            score = (s * 0.8) + ((count / total_pixels) * 0.2)
            vibrant_candidates.append({"color": (r, g, b), "score": score})
    if not vibrant_candidates:
        return []
    vibrant_candidates.sort(key=lambda x: x["score"], reverse=True)
    return [c["color"] for c in vibrant_candidates[:num_colors]]


def _load_font(font_path: Path, size: int) -> ImageFont.FreeTypeFont | ImageFont.ImageFont:
    try:
        return ImageFont.truetype(str(font_path), size)
    except OSError:
        return ImageFont.load_default(size)


def _fit_and_wrap_text(
    draw: ImageDraw.ImageDraw,
    text: str,
    font_path: Path,
    start_size: int,
    min_size: int,
    max_width: int,
) -> tuple[ImageFont.FreeTypeFont | ImageFont.ImageFont, list[str]]:
    for size in range(start_size, min_size - 1, -2):
        font = _load_font(font_path, size)
        bbox = draw.textbbox((0, 0), text, font=font)
        if (bbox[2] - bbox[0]) <= max_width:
            return font, [text]

    font = _load_font(font_path, min_size)
    words = text.split()
    if len(words) <= 1:
        return font, [text]

    lines: list[str] = []
    current = ""
    for word in words:
        candidate = f"{current} {word}".strip()
        bbox = draw.textbbox((0, 0), candidate, font=font)
        if (bbox[2] - bbox[0]) <= max_width or not current:
            current = candidate
        else:
            lines.append(current)
            current = word
    if current:
        lines.append(current)
    return font, lines[:3]


def render_invite_png(
    qr_data: str,
    guest_name: str,
    party_name: str,
    font_name: str = "Montserrat-Regular",
    logo_bytes: bytes | None = None,
    ticket_label: str | None = None,
) -> bytes:
    """Renderiza o card de convite com QR code em PNG."""
    card_width = 600
    padding = 40
    spacing = 24
    logo_aspect_ratio = 2 / 1
    max_text_width = card_width - (padding * 2)

    gradient_start = (4, 13, 42)
    gradient_end = (4, 92, 255)
    card_bg_color = (255, 255, 255, 242)
    text_color = (15, 23, 42)
    footer_color = (100, 116, 139)
    guest_name_color = (4, 92, 255)

    selected_font = font_name if font_name in ALLOWED_FONTS else "Montserrat-Regular"
    font_path = FONTS_DIR / f"{selected_font}.ttf"
    font_footer = _load_font(FONTS_DIR / "Montserrat-Regular.ttf", 14)

    logo_img_raw = None
    logo_height = 0
    if logo_bytes:
        logo_height = int(card_width / logo_aspect_ratio)
        logo_img_raw = Image.open(io.BytesIO(logo_bytes), formats=ALLOWED_LOGO_FORMATS).convert("RGBA")
        vibrant_colors = get_vibrant_colors(logo_img_raw, num_colors=2)
        if vibrant_colors:
            main_color = vibrant_colors[0]
            guest_name_color = main_color
            gradient_end = main_color
            gradient_start = tuple(int(c * 0.45) for c in main_color)

    qr_instance = qrcode.QRCode(
        version=1,
        error_correction=qrcode.constants.ERROR_CORRECT_L,
        box_size=8,
        border=2,
    )
    qr_instance.add_data(qr_data)
    qr_instance.make(fit=True)
    img_qr = qr_instance.make_image(fill_color="black", back_color="white").convert("RGB")

    measure_img = Image.new("RGB", (card_width, 100))
    measure_draw = ImageDraw.Draw(measure_img)

    font_party, party_lines = _fit_and_wrap_text(
        measure_draw, party_name, font_path, start_size=50, min_size=28, max_width=max_text_width
    )
    font_guest, guest_lines = _fit_and_wrap_text(
        measure_draw, guest_name, font_path, start_size=34, min_size=22, max_width=max_text_width
    )

    def block_height(lines: list[str], font: ImageFont.FreeTypeFont | ImageFont.ImageFont, gap: int) -> int:
        total = 0
        for idx, ln in enumerate(lines):
            bb = measure_draw.textbbox((0, 0), ln, font=font)
            total += bb[3] - bb[1]
            if idx < len(lines) - 1:
                total += gap
        return total

    party_h = block_height(party_lines, font_party, gap=8)
    guest_h = block_height(guest_lines, font_guest, gap=6)
    clean_label = (ticket_label or "").strip()
    font_badge = _load_font(FONTS_DIR / "Montserrat-Regular.ttf", 16)
    badge_h = 0
    badge_pad_x = 18
    badge_pad_y = 8
    badge_w = 0
    if clean_label:
        badge_bb = measure_draw.textbbox((0, 0), clean_label.upper(), font=font_badge)
        badge_w = min(max_text_width, (badge_bb[2] - badge_bb[0]) + badge_pad_x * 2)
        badge_h = (badge_bb[3] - badge_bb[1]) + badge_pad_y * 2
    footer_bb = measure_draw.textbbox((0, 0), f"Feito com {APP_NAME}", font=font_footer)
    footer_h = footer_bb[3] - footer_bb[1]

    badge_block = (14 + badge_h) if clean_label else 0
    content_height = (
        padding
        + party_h
        + spacing
        + img_qr.height
        + spacing
        + guest_h
        + badge_block
        + spacing
        + footer_h
        + padding
    )
    card_height = logo_height + content_height
    canvas_height = card_height + padding * 2
    canvas_width = card_width + padding * 2

    canvas = Image.new("RGB", (canvas_width, canvas_height), gradient_start)
    draw = ImageDraw.Draw(canvas)
    for y in range(canvas_height):
        ratio = y / canvas_height
        color_tuple = tuple(
            int(s * (1 - ratio) + e * ratio)
            for s, e in zip(gradient_start, gradient_end, strict=True)
        )
        draw.line([(0, y), (canvas_width, y)], fill=color_tuple)

    card_img = Image.new("RGBA", (card_width, card_height), (0, 0, 0, 0))
    ImageDraw.Draw(card_img).rounded_rectangle((0, 0, card_width, card_height), radius=30, fill=card_bg_color)

    if logo_img_raw:
        logo_fitted = ImageOps.fit(logo_img_raw, (card_width, logo_height), Image.Resampling.LANCZOS)
        mask = Image.new("L", logo_fitted.size, 0)
        mask_draw = ImageDraw.Draw(mask)
        mask_draw.rounded_rectangle((0, 0, *logo_fitted.size), radius=30, fill=255)
        mask_draw.rectangle((0, 30, *logo_fitted.size), fill=255)
        card_img.paste(logo_fitted, (0, 0), mask)

    content_draw = ImageDraw.Draw(card_img)
    current_y = logo_height + padding

    def draw_centered_lines(
        lines: list[str],
        font: ImageFont.FreeTypeFont | ImageFont.ImageFont,
        color: tuple[int, int, int],
        y_start: int,
        line_gap: int,
    ) -> int:
        y = y_start
        for ln in lines:
            bb = content_draw.textbbox((0, 0), ln, font=font)
            w = bb[2] - bb[0]
            h = bb[3] - bb[1]
            content_draw.text(((card_width - w) / 2 - bb[0], y - bb[1]), ln, font=font, fill=color)
            y += h + line_gap
        return y - line_gap

    current_y = draw_centered_lines(party_lines, font_party, text_color, current_y, line_gap=8) + spacing
    card_img.paste(img_qr, ((card_width - img_qr.width) // 2, int(current_y)))
    current_y += img_qr.height + spacing
    current_y = draw_centered_lines(guest_lines, font_guest, guest_name_color, current_y, line_gap=6)
    if clean_label:
        current_y += 14
        pill_x = (card_width - badge_w) / 2
        content_draw.rounded_rectangle(
            (pill_x, current_y, pill_x + badge_w, current_y + badge_h),
            radius=badge_h / 2,
            fill=guest_name_color,
        )
        label_txt = clean_label.upper()
        lbb = content_draw.textbbox((0, 0), label_txt, font=font_badge)
        lw = lbb[2] - lbb[0]
        lh = lbb[3] - lbb[1]
        content_draw.text(
            ((card_width - lw) / 2 - lbb[0], current_y + (badge_h - lh) / 2 - lbb[1]),
            label_txt,
            font=font_badge,
            fill=(255, 255, 255),
        )
        current_y += badge_h
    current_y += spacing
    draw_centered_lines([f"Feito com {APP_NAME}"], font_footer, footer_color, current_y, line_gap=0)

    canvas.paste(card_img, ((canvas_width - card_width) // 2, (canvas_height - card_height) // 2), card_img)

    img_io = io.BytesIO()
    canvas.save(img_io, format="PNG")
    return img_io.getvalue()
