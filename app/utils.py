import os
import io
import base64
import colorsys
import urllib.parse
import secrets
import string
import requests
import qrcode
import matplotlib
matplotlib.use('Agg')
import matplotlib.pyplot as plt

from datetime import datetime
from PIL import Image, ImageDraw, ImageFont as PILImageFont, ImageOps
from flask import current_app
from fpdf import FPDF, XPos, YPos

from app.config import Config
from app.extensions import db
from app.services.storage import get_storage_service

# Import models inside functions or use strings to avoid circular imports? 
# Usually strictly typing requires models. But Python is dynamic.
# I will import models inside functions where necessary or use argument passing style.

def _pix_local_dir():
    base = current_app.config.get('STORAGE_BASE_PATH') or Config.STORAGE_BASE_PATH
    return os.path.join(base, Config.PAYMENT_QRCODES_FOLDER_NAME)


def save_base64_as_png(base64_string, charge_id):
    """Decodifica uma string base64 e a envia para o S3 (com fallback local)."""
    if not base64_string or not charge_id:
        return None
    try:
        if "data:image/png;base64," in base64_string:
            clean_base64_string = base64_string.split(",", 1)[1]
        elif "," in base64_string and base64_string.startswith("data:image/"):
            clean_base64_string = base64_string.split(",", 1)[1]
        else:
            clean_base64_string = base64_string
        img_data = base64.b64decode(clean_base64_string)

        # Cria objeto em memória para upload
        img_io = io.BytesIO(img_data)
        filename = f"{charge_id}.png"

        local_saved = False
        try:
            local_dir = _pix_local_dir()
            os.makedirs(local_dir, exist_ok=True)
            local_path = os.path.join(local_dir, os.path.basename(filename))
            with open(local_path, 'wb') as f:
                f.write(img_data)
            local_saved = True
        except Exception as local_err:
            current_app.logger.warning(f"Erro ao salvar cache local do QR PIX ({local_err}).")

        s3_saved = False
        try:
            storage = get_storage_service()
            full_key = storage.upload_file(
                img_io,
                filename,
                folder=Config.PAYMENT_QRCODES_FOLDER_NAME,
                content_type="image/png"
            )
            s3_saved = bool(full_key)
        except Exception as s3_err:
            current_app.logger.warning(f"S3 indisponível para QR PIX ({s3_err}); usando cache local.")

        if local_saved or s3_saved:
            return filename
        return None
    except Exception as e:
        current_app.logger.error(f"Erro ao salvar imagem base64 para charge_id {charge_id}: {e}")
        return None

def delete_pix_qr_code_file(guest):
    """Deleta o arquivo de imagem do QR Code do PIX associado a um convidado do S3 e/ou cache local."""
    if guest and guest.pix_qr_code_filename:
        try:
            local_path = os.path.join(_pix_local_dir(), os.path.basename(guest.pix_qr_code_filename))
            if os.path.isfile(local_path):
                os.remove(local_path)
        except Exception as e:
            current_app.logger.warning(f"Erro ao remover QR PIX local {guest.pix_qr_code_filename}: {e}")
        try:
            storage = get_storage_service()
            folder = Config.PAYMENT_QRCODES_FOLDER_NAME
            # O banco guarda 'filename.png', mas no S3 está em 'payment_qrcodes/filename.png'
            key = f"{folder}/{guest.pix_qr_code_filename}"
            if storage.delete_file(key):
                current_app.logger.info(f"Arquivo QR Code PIX {key} deletado do S3 com sucesso.")
        except Exception as e:
            current_app.logger.error(f"Erro ao deletar o arquivo QR Code PIX {guest.pix_qr_code_filename}: {e}")

def get_vibrant_colors(pil_img, num_colors=2):
    img = pil_img.copy().convert("RGBA")
    img.thumbnail((100, 100))
    all_colors = img.getcolors(img.size[0] * img.size[1])
    if not all_colors: return []
    vibrant_candidates = []
    for count, rgba in all_colors:
        r, g, b, a = rgba
        if a < 128: continue
        h, s, v = colorsys.rgb_to_hsv(r / 255.0, g / 255.0, b / 255.0)
        if s > 0.35 and 0.3 < v < 0.95:
            score = (s * 0.8) + (count / (img.size[0] * img.size[1]) * 0.2)
            vibrant_candidates.append({'color': (r, g, b), 'score': score})
    if not vibrant_candidates: return []
    vibrant_candidates.sort(key=lambda x: x['score'], reverse=True)
    return [c['color'] for c in vibrant_candidates[:num_colors]]

def _fit_and_wrap_text(draw, text, font_path, start_size, min_size, max_width, fallback_size=32):
    """Ajusta tamanho da fonte e quebra em até 2 linhas para evitar corte lateral no convite."""
    def load_font(size):
        try:
            return PILImageFont.truetype(font_path, size)
        except IOError:
            return PILImageFont.load_default(size)

    for size in range(start_size, min_size - 1, -2):
        font = load_font(size)
        bbox = draw.textbbox((0, 0), text, font=font)
        if (bbox[2] - bbox[0]) <= max_width:
            return font, [text]

    font = load_font(min_size)
    words = text.split()
    if len(words) <= 1:
        return font, [text]

    lines = []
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


def generate_qr_code_image(qr_data, guest_name, party, output_format='PNG', font_override=None):
    try:
        CARD_WIDTH, PADDING, SPACING, LOGO_ASPECT_RATIO = 600, 40, 24, 2 / 1
        MAX_TEXT_WIDTH = CARD_WIDTH - (PADDING * 2)
        GRADIENT_START, GRADIENT_END = (4, 13, 42), (4, 92, 255)
        CARD_BG_COLOR, TEXT_COLOR, FOOTER_COLOR = (255, 255, 255, 242), (15, 23, 42), (100, 116, 139)
        GUEST_NAME_COLOR = (4, 92, 255)

        selected_font_name = font_override if font_override else (party.invite_font if party.invite_font else 'Montserrat-Regular')
        if not isinstance(selected_font_name, str) or selected_font_name not in Config.INVITE_FONTS:
            selected_font_name = 'Montserrat-Regular'

        font_path = os.path.join(current_app.root_path, 'static', 'fonts', f"{selected_font_name}.ttf")
        font_footer_path = os.path.join(current_app.root_path, "static", "fonts", "Montserrat-Regular.ttf")

        try:
            font_footer = PILImageFont.truetype(font_footer_path, 14)
        except IOError:
            font_footer = PILImageFont.load_default(14)

        logo_img_raw, logo_height = None, 0
        if party.logo_filename:
            try:
                local_logo_path = os.path.join(Config.STORAGE_BASE_PATH, Config.PARTY_LOGOS_FOLDER_NAME, party.logo_filename)
                if os.path.isfile(local_logo_path):
                    with open(local_logo_path, 'rb') as f:
                        logo_bytes = f.read()
                else:
                    storage = get_storage_service()
                    key = f"{Config.PARTY_LOGOS_FOLDER_NAME}/{party.logo_filename}"
                    response = storage.s3_client.get_object(Bucket=storage.bucket_name, Key=key)
                    logo_bytes = response['Body'].read()

                logo_height = int(CARD_WIDTH / LOGO_ASPECT_RATIO)
                logo_img_raw = Image.open(io.BytesIO(logo_bytes)).convert("RGBA")
                try:
                    vibrant_colors = get_vibrant_colors(logo_img_raw, num_colors=2)
                    if len(vibrant_colors) >= 1:
                        main_color = vibrant_colors[0]
                        GUEST_NAME_COLOR, GRADIENT_END = main_color, main_color
                        GRADIENT_START = tuple(int(c * 0.45) for c in main_color)
                except Exception as e:
                    current_app.logger.warning(f"Não foi possível extrair cores: {e}.")
            except Exception as e:
                current_app.logger.warning(f"Falha ao carregar logo: {e}")

        qr_instance = qrcode.QRCode(version=1, error_correction=qrcode.constants.ERROR_CORRECT_L, box_size=8, border=2)
        qr_instance.add_data(qr_data)
        qr_instance.make(fit=True)
        img_qr = qr_instance.make_image(fill_color="black", back_color="white").convert('RGB')

        measure_img = Image.new('RGB', (CARD_WIDTH, 100))
        measure_draw = ImageDraw.Draw(measure_img)

        font_party_name, party_lines = _fit_and_wrap_text(
            measure_draw, party.name, font_path, start_size=50, min_size=28, max_width=MAX_TEXT_WIDTH
        )
        font_guest_name, guest_lines = _fit_and_wrap_text(
            measure_draw, guest_name, font_path, start_size=34, min_size=22, max_width=MAX_TEXT_WIDTH
        )

        def block_height(lines, font, line_gap=8):
            total = 0
            for idx, ln in enumerate(lines):
                bb = measure_draw.textbbox((0, 0), ln, font=font)
                total += (bb[3] - bb[1])
                if idx < len(lines) - 1:
                    total += line_gap
            return total

        party_h = block_height(party_lines, font_party_name, line_gap=8)
        guest_h = block_height(guest_lines, font_guest_name, line_gap=6)
        footer_bb = measure_draw.textbbox((0, 0), "Feito com QRPass", font=font_footer)
        footer_h = footer_bb[3] - footer_bb[1]

        content_height = PADDING + party_h + SPACING + img_qr.height + SPACING + guest_h + SPACING + footer_h + PADDING
        card_height = logo_height + content_height
        canvas_height, canvas_width = card_height + PADDING * 2, CARD_WIDTH + PADDING * 2

        canvas = Image.new('RGB', (canvas_width, canvas_height), GRADIENT_START)
        draw = ImageDraw.Draw(canvas)
        for y in range(canvas_height):
            ratio = y / canvas_height
            color_tuple = tuple(int(start * (1 - ratio) + end * ratio) for start, end in zip(GRADIENT_START, GRADIENT_END))
            draw.line([(0, y), (canvas_width, y)], fill=color_tuple)

        card_img = Image.new('RGBA', (CARD_WIDTH, card_height), (0, 0, 0, 0))
        ImageDraw.Draw(card_img).rounded_rectangle((0, 0, CARD_WIDTH, card_height), radius=30, fill=CARD_BG_COLOR)

        if logo_img_raw:
            logo_fitted = ImageOps.fit(logo_img_raw, (CARD_WIDTH, logo_height), Image.Resampling.LANCZOS)
            mask = Image.new('L', logo_fitted.size, 0)
            mask_draw = ImageDraw.Draw(mask)
            mask_draw.rounded_rectangle((0, 0, *logo_fitted.size), radius=30, fill=255)
            mask_draw.rectangle((0, 30, *logo_fitted.size), fill=255)
            card_img.paste(logo_fitted, (0, 0), mask)

        content_draw = ImageDraw.Draw(card_img)
        current_y = logo_height + PADDING

        def draw_centered_lines(lines, font, color, y_start, line_gap=8):
            y = y_start
            for ln in lines:
                bb = content_draw.textbbox((0, 0), ln, font=font)
                w = bb[2] - bb[0]
                h = bb[3] - bb[1]
                content_draw.text(((CARD_WIDTH - w) / 2 - bb[0], y - bb[1]), ln, font=font, fill=color)
                y += h + line_gap
            return y - line_gap

        current_y = draw_centered_lines(party_lines, font_party_name, TEXT_COLOR, current_y, line_gap=8) + SPACING
        card_img.paste(img_qr, ((CARD_WIDTH - img_qr.width) // 2, int(current_y)))
        current_y += img_qr.height + SPACING
        current_y = draw_centered_lines(guest_lines, font_guest_name, GUEST_NAME_COLOR, current_y, line_gap=6) + SPACING
        draw_centered_lines(["Feito com QRPass"], font_footer, FOOTER_COLOR, current_y, line_gap=0)

        canvas.paste(card_img, ((canvas_width - CARD_WIDTH) // 2, (canvas_height - card_height) // 2), card_img)

        img_io = io.BytesIO()
        canvas.save(img_io, format=output_format)
        img_io.seek(0)
        return img_io

    except Exception as e:
        current_app.logger.error(f"Erro ao gerar imagem do QR Code: {e}")
        return None

def generate_unique_code(model, field, length=8, chars=string.ascii_uppercase + string.digits):
    while True:
        # secrets.choice usa CSPRNG; tokens são capacidades de segurança
        code = ''.join(secrets.choice(chars) for _ in range(length))
        if not db.session.query(model).filter(getattr(model, field) == code).first():
            return code

def _abacate_api_key():
    return (
        current_app.config.get('ABACATE_API_KEY')
        or os.environ.get('ABACATE_API_KEY')
        or Config.ABACATE_API_KEY
    )


def create_abacatepay_charge(amount, description, customer_info):
    url = "https://api.abacatepay.com/v2/transparents/create"
    headers = {"Authorization": f"Bearer {_abacate_api_key()}", "Content-Type": "application/json"}
    pix_data = {
        "amount": int(round(amount * 100)),
        "expiresIn": 3600,
        "description": description,
    }
    if customer_info:
        pix_data["customer"] = customer_info
    payload = {
        "method": "PIX",
        "data": pix_data,
    }
    current_app.logger.info("Chamando AbacatePay v2 /transparents/create para cobrança PIX.")
    response = requests.post(url, json=payload, headers=headers, timeout=10)
    if not response.ok:
        current_app.logger.error(f"AbacatePay v2 create erro {response.status_code}: {response.text}")
    response.raise_for_status()
    data = response.json().get('data', {})
    if not all([data.get('brCodeBase64'), data.get('brCode'), data.get('id')]):
        raise ValueError("Resposta da API de PIX incompleta ou sem dados do QR Code.")
    return data

def check_abacatepay_status(charge_id):
    url = "https://api.abacatepay.com/v2/transparents/check"
    headers = {"Authorization": f"Bearer {_abacate_api_key()}"}
    params = {"id": charge_id}
    current_app.logger.info(f"Chamando AbacatePay v2 /transparents/check para charge_id: {charge_id}")
    response = requests.get(url, headers=headers, params=params, timeout=10)
    if not response.ok:
        current_app.logger.error(f"AbacatePay v2 check erro {response.status_code}: {response.text}")
    response.raise_for_status()
    data = response.json().get('data', {})
    if not data.get('status'):
        raise ValueError("Resposta da API de PIX incompleta (status ausente).")
    return data

def generate_google_maps_url(location_query):
    if not location_query: return None
    base_url = "https://www.google.com/maps/search/?api=1&query="
    return base_url + urllib.parse.quote_plus(location_query)

def get_party_stats_data(party_id):
    # Avoid circular import
    from app.models import Guest, Party
    
    total_invited = Guest.query.filter_by(party_id=party_id).count()
    entered_count = Guest.query.filter_by(party_id=party_id, entered=True).count()
    not_entered_count = total_invited - entered_count
    
    # This might fail if called without valid context or session, but should be fine in requests
    total_revenue = db.session.query(db.func.sum(Guest.purchase_price)).filter(
        Guest.party_id == party_id,
        Guest.payment_status == 'paid'
    ).scalar() or 0.0

    total_paid_tickets = Guest.query.filter_by(party_id=party_id, payment_status='paid').count()

    return {
        'total_invited': total_invited,
        'total_paid_tickets': total_paid_tickets,
        'entered_count': entered_count,
        'not_entered_count': not_entered_count,
        'percentage_entered': round((entered_count / total_invited) * 100, 2) if total_invited > 0 else 0.0,
        'total_revenue': total_revenue
    }

def get_all_guests_for_export(party_id):
    from app.models import Guest
    return Guest.query.filter_by(party_id=party_id).all()

def sanitize_csv_cell(value):
    """Neutraliza fórmulas de planilha (CSV injection) mantendo o valor legível."""
    if value is None:
        return ''
    text = str(value)
    # Excel/LibreOffice interpretam células iniciadas por =, +, -, @, TAB ou CR
    if text[:1] in ('=', '+', '-', '@', '\t', '\r'):
        return "'" + text
    return text


class PDF(FPDF):
    # Paleta alinhada ao design do QRPass (#040d2a, #081d5c, #045cff, #10b981)
    NAVY = (4, 13, 42)
    DEEP_BLUE = (8, 29, 92)
    COBALT = (4, 92, 255)
    EMERALD = (16, 185, 129)
    ROSE = (225, 29, 72)
    INK = (15, 23, 42)
    MUTED = (100, 116, 139)
    CARD_BG = (243, 246, 252)
    ZEBRA_BG = (248, 250, 255)
    RULE = (214, 224, 240)

    def __init__(self, orientation='P', unit='mm', format='A4', party_name=''):
        super().__init__(orientation, unit, format)
        self.montserrat_font_path = Config.FONT_PATH
        self.font_name = 'Montserrat'
        self.default_font = 'Helvetica'
        self.current_font_family = self.default_font
        self.party_name = party_name
        if os.path.exists(self.montserrat_font_path):
            try:
                self.add_font(self.font_name, '', self.montserrat_font_path)
                self.add_font(self.font_name, 'B', self.montserrat_font_path)
                self.add_font(self.font_name, 'I', self.montserrat_font_path)
                self.current_font_family = self.font_name
            except Exception:
                current_app.logger.warning(f"Erro ao carregar fonte Montserrat de {self.montserrat_font_path}. Usando fonte padrão.")
                pass

    def header(self):
        # Cabeçalho escuro em azul-marinho QRPass
        self.set_fill_color(*self.NAVY)
        self.rect(0, 0, self.w, 28, 'F')
        self.set_fill_color(*self.COBALT)
        self.rect(0, 27, self.w, 1.2, 'F')

        self.set_xy(self.l_margin, 6)
        self.set_font(self.current_font_family, 'B', 9)
        self.set_text_color(164, 216, 255)
        self.cell(0, 5, 'QRPASS · RELATÓRIO DO EVENTO', border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align='L')

        self.set_x(self.l_margin)
        self.set_font(self.current_font_family, 'B', 15)
        self.set_text_color(255, 255, 255)
        self.cell(0, 9, self.party_name, border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align='L')

        self.set_text_color(*self.INK)
        self.set_y(35)

    def footer(self):
        self.set_y(-14)
        self.set_draw_color(*self.RULE)
        self.line(self.l_margin, self.get_y(), self.w - self.r_margin, self.get_y())
        self.set_y(-12)
        self.set_font(self.current_font_family, '', 8)
        self.set_text_color(*self.MUTED)
        self.cell(90, 6, f'Gerado em {datetime.now(Config.BRASILIA_TZ).strftime("%d/%m/%Y às %H:%M")}', border=0, align='L')
        self.cell(0, 6, f'Página {self.page_no()}/{{nb}}', border=0, align='R')

    def draw_stats_summary(self, stats_data):
        self.set_font(self.current_font_family, 'B', 11)
        self.set_text_color(*self.INK)
        self.cell(0, 8, "Resumo do evento", border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align='L')
        self.ln(2)

        usable_w = self.w - self.l_margin - self.r_margin
        gap = 4
        cols = 3
        card_w = (usable_w - gap * (cols - 1)) / cols
        card_h = 17
        base_x = self.l_margin
        base_y = self.get_y()

        stats_items = [
            ("Total de convidados", str(stats_data['total_invited']), self.INK),
            ("Entraram", str(stats_data['entered_count']), self.EMERALD),
            ("Não entraram", str(stats_data['not_entered_count']), self.ROSE),
            ("Comparecimento", f"{stats_data['percentage_entered']:.1f}%", self.COBALT),
            ("Ingressos pagos", str(stats_data['total_paid_tickets']), self.DEEP_BLUE),
            ("Faturamento total", f"R$ {stats_data['total_revenue']:.2f}", self.EMERALD),
        ]

        for i, (label, value, val_color) in enumerate(stats_items):
            col = i % cols
            row = i // cols
            x = base_x + col * (card_w + gap)
            y = base_y + row * (card_h + gap)

            self.set_fill_color(*self.CARD_BG)
            self.set_draw_color(*self.RULE)
            self.rect(x, y, card_w, card_h, 'FD')

            # Faixa superior azul cobalto
            self.set_fill_color(*self.COBALT)
            self.rect(x, y, card_w, 1.0, 'F')

            self.set_xy(x + 3, y + 3)
            self.set_text_color(*self.MUTED)
            self.set_font(self.current_font_family, '', 8)
            self.cell(card_w - 6, 4.5, label, border=0, align='L')

            self.set_xy(x + 3, y + 8.5)
            self.set_text_color(*val_color)
            self.set_font(self.current_font_family, 'B', 11.5)
            self.cell(card_w - 6, 6, value, border=0, align='L')

        self.set_text_color(*self.INK)
        rows = (len(stats_items) + cols - 1) // cols
        self.set_y(base_y + rows * (card_h + gap) + 2)

    def draw_pie_chart(self, stats_data, y_offset, chart_size_mm=82):
        labels = ('Entraram', 'Não Entraram')
        sizes = [stats_data['entered_count'], stats_data['not_entered_count']]
        colors = ['#10B981', '#081D5C']

        if sum(sizes) == 0:
            self.set_font(self.current_font_family, 'I', 10)
            self.set_text_color(*self.MUTED)
            self.cell(0, 10, "Sem dados de comparecimento para o gráfico.", new_x=XPos.LMARGIN, new_y=YPos.NEXT, align='C')
            self.ln(4)
            return

        fig, ax = plt.subplots(figsize=(chart_size_mm / 25.4, chart_size_mm / 25.4), dpi=150)
        wedges, _, autotexts = ax.pie(
            sizes,
            explode=(0.03, 0) if sizes[0] > 0 and sizes[1] > 0 else (0, 0),
            labels=None,
            colors=colors,
            autopct='%1.1f%%',
            pctdistance=0.76,
            startangle=90,
            wedgeprops=dict(width=0.46, edgecolor='white', linewidth=2)
        )
        for autotext in autotexts:
            autotext.set_color('white')
            autotext.set_fontweight('bold')
            autotext.set_fontsize(8.5)
        ax.axis('equal')
        ax.legend(
            wedges,
            [f'{l} ({s})' for l, s in zip(labels, sizes)],
            loc="center left",
            bbox_to_anchor=(1.02, 0.5),
            frameon=False,
            fontsize=8.5
        )

        img_buffer = io.BytesIO()
        plt.savefig(img_buffer, format='png', bbox_inches='tight', transparent=True, pad_inches=0.05)
        plt.close(fig)

        self.image(img_buffer, x=(self.w - chart_size_mm) / 2 - 12, y=self.get_y(), w=chart_size_mm + 24)
        self.set_y(self.get_y() + chart_size_mm * 0.78 + 6)

    def chapter_body(self, guests_data_table):
        self.set_font(self.current_font_family, 'B', 11)
        self.set_text_color(*self.INK)
        self.cell(0, 8, "Lista de convidados", border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align='L')
        self.ln(2)

        col_widths = {
            "name": 48,
            "payment_status": 22,
            "purchase_price": 20,
            "purchased_by": 27,
            "status": 18,
            "check_in": 30,
            "added_by": 25
        }
        total_width = sum(col_widths.values())
        start_x = self.l_margin + (self.w - 2 * self.l_margin - total_width) / 2

        def draw_table_header():
            self.set_x(start_x)
            self.set_font(self.current_font_family, 'B', 8.5)
            self.set_fill_color(*self.DEEP_BLUE)
            self.set_text_color(255, 255, 255)
            self.set_draw_color(*self.DEEP_BLUE)
            self.cell(col_widths["name"], 8, 'Nome', 1, 0, 'L', 1)
            self.cell(col_widths["payment_status"], 8, 'Pagamento', 1, 0, 'C', 1)
            self.cell(col_widths["purchase_price"], 8, 'Valor', 1, 0, 'C', 1)
            self.cell(col_widths["purchased_by"], 8, 'Comprado por', 1, 0, 'C', 1)
            self.cell(col_widths["status"], 8, 'Entrou', 1, 0, 'C', 1)
            self.cell(col_widths["check_in"], 8, 'Check-in', 1, 0, 'C', 1)
            self.cell(col_widths["added_by"], 8, 'Adicionado por', 1, 1, 'C', 1)
            self.set_draw_color(*self.RULE)

        draw_table_header()

        self.set_font(self.current_font_family, '', 8)
        for i, guest_obj in enumerate(guests_data_table):
            if self.get_y() > 268:
                self.add_page()
                draw_table_header()

            self.set_x(start_x)
            fill = i % 2 == 1
            if fill:
                self.set_fill_color(*self.ZEBRA_BG)

            payment_status_display = {
                'not_applicable': 'Gratuito',
                'pending_owner_invite': 'Aguard. Pgto.',
                'pending': 'Aguard. Pgto.',
                'paid': 'Pago',
                'failed': 'Falhou'
            }.get(guest_obj.payment_status, guest_obj.payment_status)

            purchase_price_display = f"R$ {guest_obj.purchase_price:.2f}" if guest_obj.purchase_price is not None else '-'
            purchased_by_name = guest_obj.purchaser.username if guest_obj.purchaser else '-'
            added_by_name = guest_obj.adder.username if guest_obj.adder else '-'

            self.set_text_color(*self.INK)
            self.cell(col_widths["name"], 7, guest_obj.name[:30], 1, 0, 'L', fill)
            self.cell(col_widths["payment_status"], 7, payment_status_display, 1, 0, 'C', fill)
            self.cell(col_widths["purchase_price"], 7, purchase_price_display, 1, 0, 'C', fill)
            self.cell(col_widths["purchased_by"], 7, purchased_by_name[:16], 1, 0, 'C', fill)

            if guest_obj.entered:
                self.set_text_color(*self.EMERALD)
                self.cell(col_widths["status"], 7, 'Sim', 1, 0, 'C', fill)
            else:
                self.set_text_color(*self.MUTED)
                self.cell(col_widths["status"], 7, 'Não', 1, 0, 'C', fill)

            self.set_text_color(*self.INK)
            self.cell(col_widths["check_in"], 7, guest_obj.get_check_in_time_str(), 1, 0, 'C', fill)
            self.cell(col_widths["added_by"], 7, added_by_name[:15], 1, 1, 'C', fill)
