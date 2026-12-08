import io
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo

from fpdf import FPDF, XPos, YPos
from matplotlib.backends.backend_agg import FigureCanvasAgg
from matplotlib.figure import Figure

from .branding import APP_NAME_UPPER

FONTS_DIR = Path(__file__).resolve().parent.parent / "fonts"
BRASILIA_TZ = ZoneInfo("America/Sao_Paulo")


class EventReportPDF(FPDF):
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

    def __init__(self, party_name: str):
        super().__init__(orientation="P", unit="mm", format="A4")
        self.party_name = party_name
        self.current_font_family = "Helvetica"
        font_path = FONTS_DIR / "Montserrat-Regular.ttf"
        if font_path.is_file():
            self.add_font("Montserrat", "", str(font_path))
            self.add_font("Montserrat", "B", str(font_path))
            self.add_font("Montserrat", "I", str(font_path))
            self.current_font_family = "Montserrat"

    def header(self):
        self.set_fill_color(*self.NAVY)
        self.rect(0, 0, self.w, 28, "F")
        self.set_fill_color(*self.COBALT)
        self.rect(0, 27, self.w, 1.2, "F")

        self.set_xy(self.l_margin, 6)
        self.set_font(self.current_font_family, "B", 9)
        self.set_text_color(164, 216, 255)
        self.cell(
            0,
            5,
            f"{APP_NAME_UPPER} · RELATÓRIO DO EVENTO",
            border=0,
            new_x=XPos.LMARGIN,
            new_y=YPos.NEXT,
            align="L",
        )

        self.set_x(self.l_margin)
        self.set_font(self.current_font_family, "B", 15)
        self.set_text_color(255, 255, 255)
        self.cell(0, 9, self.party_name, border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align="L")

        self.set_text_color(*self.INK)
        self.set_y(35)

    def footer(self):
        self.set_y(-14)
        self.set_draw_color(*self.RULE)
        self.line(self.l_margin, self.get_y(), self.w - self.r_margin, self.get_y())
        self.set_y(-12)
        self.set_font(self.current_font_family, "", 8)
        self.set_text_color(*self.MUTED)
        now_str = datetime.now(BRASILIA_TZ).strftime("%d/%m/%Y às %H:%M")
        self.cell(90, 6, f"Gerado em {now_str}", border=0, align="L")
        self.cell(0, 6, f"Página {self.page_no()}/{{nb}}", border=0, align="R")

    def draw_stats_summary(self, stats: dict):
        self.set_font(self.current_font_family, "B", 11)
        self.set_text_color(*self.INK)
        self.cell(0, 8, "Resumo do evento", border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align="L")
        self.ln(2)

        usable_w = self.w - self.l_margin - self.r_margin
        gap = 4
        cols = 3
        card_w = (usable_w - gap * (cols - 1)) / cols
        card_h = 17
        base_x = self.l_margin
        base_y = self.get_y()

        stats_items = [
            ("Total de convidados", str(stats["total_invited"]), self.INK),
            ("Entraram", str(stats["entered_count"]), self.EMERALD),
            ("Não entraram", str(stats["not_entered_count"]), self.ROSE),
            ("Comparecimento", f"{stats['percentage_entered']:.1f}%", self.COBALT),
            ("Ingressos pagos", str(stats["total_paid_tickets"]), self.DEEP_BLUE),
            ("Faturamento total", f"R$ {stats['total_revenue']:.2f}", self.EMERALD),
        ]

        for i, (label, value, val_color) in enumerate(stats_items):
            col = i % cols
            row = i // cols
            x = base_x + col * (card_w + gap)
            y = base_y + row * (card_h + gap)

            self.set_fill_color(*self.CARD_BG)
            self.set_draw_color(*self.RULE)
            self.rect(x, y, card_w, card_h, "FD")

            self.set_fill_color(*self.COBALT)
            self.rect(x, y, card_w, 1.0, "F")

            self.set_xy(x + 3, y + 3)
            self.set_text_color(*self.MUTED)
            self.set_font(self.current_font_family, "", 8)
            self.cell(card_w - 6, 4.5, label, border=0, align="L")

            self.set_xy(x + 3, y + 8.5)
            self.set_text_color(*val_color)
            self.set_font(self.current_font_family, "B", 11.5)
            self.cell(card_w - 6, 6, value, border=0, align="L")

        self.set_text_color(*self.INK)
        rows = (len(stats_items) + cols - 1) // cols
        self.set_y(base_y + rows * (card_h + gap) + 2)

    def draw_pie_chart(self, stats: dict, chart_size_mm: float = 82):
        labels = ("Entraram", "Não Entraram")
        sizes = [stats["entered_count"], stats["not_entered_count"]]
        colors = ["#10B981", "#081D5C"]

        if sum(sizes) == 0:
            self.set_font(self.current_font_family, "I", 10)
            self.set_text_color(*self.MUTED)
            self.cell(
                0,
                10,
                "Sem dados de comparecimento para o gráfico.",
                new_x=XPos.LMARGIN,
                new_y=YPos.NEXT,
                align="C",
            )
            self.ln(4)
            return

        fig = Figure(figsize=(chart_size_mm / 25.4, chart_size_mm / 25.4), dpi=150)
        FigureCanvasAgg(fig)
        ax = fig.add_subplot(111)
        wedges, _, autotexts = ax.pie(
            sizes,
            explode=(0.03, 0) if sizes[0] > 0 and sizes[1] > 0 else (0, 0),
            labels=None,
            colors=colors,
            autopct="%1.1f%%",
            pctdistance=0.76,
            startangle=90,
            wedgeprops={"width": 0.46, "edgecolor": "white", "linewidth": 2},
        )
        for autotext in autotexts:
            autotext.set_color("white")
            autotext.set_fontweight("bold")
            autotext.set_fontsize(8.5)
        ax.axis("equal")
        ax.legend(
            wedges,
            [f"{lbl} ({sz})" for lbl, sz in zip(labels, sizes, strict=True)],
            loc="center left",
            bbox_to_anchor=(1.02, 0.5),
            frameon=False,
            fontsize=8.5,
        )

        img_buffer = io.BytesIO()
        fig.savefig(img_buffer, format="png", bbox_inches="tight", transparent=True, pad_inches=0.05)
        fig.clear()
        img_buffer.seek(0)

        self.image(img_buffer, x=(self.w - chart_size_mm) / 2 - 12, y=self.get_y(), w=chart_size_mm + 24)
        self.set_y(self.get_y() + chart_size_mm * 0.78 + 6)

    def draw_guests_table(self, guests: list[dict]):
        self.set_font(self.current_font_family, "B", 11)
        self.set_text_color(*self.INK)
        self.cell(0, 8, "Lista de convidados", border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align="L")
        self.ln(2)

        has_tiers = any(bool((g.get("ticket_tier") or "").strip()) for g in guests)
        if has_tiers:
            col_widths = {
                "name": 38,
                "tier": 26,
                "payment_status": 20,
                "purchase_price": 18,
                "purchased_by": 23,
                "status": 15,
                "check_in": 29,
                "added_by": 21,
            }
        else:
            col_widths = {
                "name": 48,
                "payment_status": 22,
                "purchase_price": 20,
                "purchased_by": 27,
                "status": 18,
                "check_in": 30,
                "added_by": 25,
            }
        total_width = sum(col_widths.values())
        start_x = self.l_margin + (self.w - 2 * self.l_margin - total_width) / 2

        def draw_table_header():
            self.set_x(start_x)
            self.set_font(self.current_font_family, "B", 8.5)
            self.set_fill_color(*self.DEEP_BLUE)
            self.set_text_color(255, 255, 255)
            self.set_draw_color(*self.DEEP_BLUE)
            self.cell(col_widths["name"], 8, "Nome", 1, 0, "L", 1)
            if has_tiers:
                self.cell(col_widths["tier"], 8, "Lote", 1, 0, "C", 1)
            self.cell(col_widths["payment_status"], 8, "Pagamento", 1, 0, "C", 1)
            self.cell(col_widths["purchase_price"], 8, "Valor", 1, 0, "C", 1)
            self.cell(col_widths["purchased_by"], 8, "Comprado por", 1, 0, "C", 1)
            self.cell(col_widths["status"], 8, "Entrou", 1, 0, "C", 1)
            self.cell(col_widths["check_in"], 8, "Check-in", 1, 0, "C", 1)
            self.cell(col_widths["added_by"], 8, "Adicionado por", 1, 1, "C", 1)
            self.set_draw_color(*self.RULE)

        draw_table_header()

        payment_labels = {
            "not_applicable": "Gratuito",
            "pending_owner_invite": "Aguard. Pgto.",
            "pending": "Aguard. Pgto.",
            "paid": "Pago",
            "failed": "Falhou",
            "refunded": "Estornado",
        }

        self.set_font(self.current_font_family, "", 8)
        for i, guest in enumerate(guests):
            if self.get_y() > 268:
                self.add_page()
                draw_table_header()

            self.set_x(start_x)
            fill = i % 2 == 1
            if fill:
                self.set_fill_color(*self.ZEBRA_BG)

            status_display = payment_labels.get(guest["payment_status"], guest["payment_status"])
            price_val = guest.get("purchase_price")
            price_display = f"R$ {price_val:.2f}" if price_val is not None else "-"
            purchased_by = guest.get("purchased_by") or "-"
            added_by = guest.get("added_by") or "-"

            self.set_text_color(*self.INK)
            name_limit = 24 if has_tiers else 30
            self.cell(col_widths["name"], 7, str(guest["name"])[:name_limit], 1, 0, "L", fill)
            if has_tiers:
                tier_display = (guest.get("ticket_tier") or "-")[:16]
                self.cell(col_widths["tier"], 7, tier_display, 1, 0, "C", fill)
            self.cell(col_widths["payment_status"], 7, status_display, 1, 0, "C", fill)
            self.cell(col_widths["purchase_price"], 7, price_display, 1, 0, "C", fill)
            self.cell(col_widths["purchased_by"], 7, str(purchased_by)[:16], 1, 0, "C", fill)

            if guest["entered"]:
                self.set_text_color(*self.EMERALD)
                self.cell(col_widths["status"], 7, "Sim", 1, 0, "C", fill)
            else:
                self.set_text_color(*self.MUTED)
                self.cell(col_widths["status"], 7, "Não", 1, 0, "C", fill)

            self.set_text_color(*self.INK)
            self.cell(col_widths["check_in"], 7, str(guest.get("check_in_time") or "N/A"), 1, 0, "C", fill)
            self.cell(col_widths["added_by"], 7, str(added_by)[:15], 1, 1, "C", fill)


def render_event_pdf(party_name: str, stats: dict, guests: list[dict]) -> bytes:
    """Gera o relatório PDF completo do evento."""
    pdf = EventReportPDF(party_name=party_name)
    pdf.set_auto_page_break(auto=True, margin=15)
    pdf.alias_nb_pages()
    pdf.add_page()

    pdf.draw_stats_summary(stats)
    pdf.ln(4)

    pdf.set_font(pdf.current_font_family, "B", 11)
    pdf.set_text_color(*pdf.INK)
    pdf.cell(0, 8, "Gráfico de comparecimento", border=0, new_x=XPos.LMARGIN, new_y=YPos.NEXT, align="L")
    pdf.ln(2)
    pdf.draw_pie_chart(stats)

    if guests:
        pdf.draw_guests_table(guests)
    else:
        pdf.set_font(pdf.current_font_family, "I", 10)
        pdf.cell(0, 10, "Nenhum convidado na lista.", 0, 1, "C")

    return bytes(pdf.output())
