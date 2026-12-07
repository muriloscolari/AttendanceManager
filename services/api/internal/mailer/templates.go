package mailer

import (
	"bytes"
	"fmt"
	"html/template"
	"strings"
)

type OrderEmailItem struct {
	Label      string
	Quantity   int
	PriceBRL   string
}

type OrderEmailGuest struct {
	Name      string
	TierLabel string
}

type OrderEmailData struct {
	BuyerName          string
	PartyName          string
	PartyDate          string
	PartyLocation      string
	TotalBRL           string
	OrderURL           string
	ClaimURL           string
	AttachmentsCount   int
	TotalTicketsCount  int
	Items              []OrderEmailItem
	Guests             []OrderEmailGuest
}

type RecoveryOrderLink struct {
	PartyName string
	EventDate string
	Quantity  int
	TotalBRL  string
	OrderURL  string
}

type RecoveryEmailData struct {
	Orders []RecoveryOrderLink
}

var orderEmailHTMLTmpl = template.Must(template.New("order_email").Parse(`<!DOCTYPE html>
<html lang="pt-BR">
<head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:24px;background:#f4f6fb;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#0f172a;">
  <div style="max-width:580px;margin:0 auto;background:#ffffff;border:1px solid #d6e0f0;border-radius:12px;overflow:hidden;">
    <div style="background:#040d2a;padding:24px 28px;color:#ffffff;">
      <div style="font-size:11px;letter-spacing:0.12em;text-transform:uppercase;color:#a4d8ff;font-weight:700;">ENTRIQ · INGRESSOS CONFIRMADOS</div>
      <h1 style="margin:8px 0 0;font-size:22px;line-height:1.25;">{{.PartyName}}</h1>
    </div>
    <div style="padding:28px;">
      <p style="margin:0 0 16px;font-size:15px;">Olá{{if .BuyerName}}, <strong>{{.BuyerName}}</strong>{{end}}!</p>
      <p style="margin:0 0 20px;font-size:14px;color:#475569;">Seu pedido está confirmado. Apresente o QR Code de cada participante na portaria do evento.</p>

      {{if or .PartyDate .PartyLocation}}
      <div style="background:#f8fafc;border:1px solid #e2e8f0;border-radius:8px;padding:12px 16px;margin-bottom:20px;font-size:13px;color:#334155;">
        {{if .PartyDate}}<div><strong>Data:</strong> {{.PartyDate}}</div>{{end}}
        {{if .PartyLocation}}<div style="margin-top:4px;"><strong>Local:</strong> {{.PartyLocation}}</div>{{end}}
      </div>
      {{end}}

      {{if .Items}}
      <table style="width:100%;border-collapse:collapse;margin-bottom:20px;font-size:13px;">
        <thead>
          <tr style="border-bottom:1px solid #e2e8f0;color:#64748b;text-align:left;">
            <th style="padding:6px 0;">Ingresso</th>
            <th style="padding:6px 0;text-align:center;">Qtd</th>
            <th style="padding:6px 0;text-align:right;">Valor</th>
          </tr>
        </thead>
        <tbody>
          {{range .Items}}
          <tr style="border-bottom:1px solid #f1f5f9;">
            <td style="padding:8px 0;">{{.Label}}</td>
            <td style="padding:8px 0;text-align:center;">{{.Quantity}}</td>
            <td style="padding:8px 0;text-align:right;">{{.PriceBRL}}</td>
          </tr>
          {{end}}
        </tbody>
        <tfoot>
          <tr>
            <td colspan="2" style="padding:10px 0 0;font-weight:700;">Total</td>
            <td style="padding:10px 0 0;text-align:right;font-weight:700;color:#059669;">{{.TotalBRL}}</td>
          </tr>
        </tfoot>
      </table>
      {{end}}

      <div style="margin-bottom:20px;">
        <div style="font-size:12px;font-weight:700;text-transform:uppercase;letter-spacing:0.06em;color:#64748b;margin-bottom:8px;">Participantes ({{.TotalTicketsCount}})</div>
        <ul style="margin:0;padding-left:18px;font-size:14px;color:#1e293b;">
          {{range .Guests}}
          <li style="margin-bottom:4px;">{{.Name}}{{if .TierLabel}} <span style="color:#64748b;font-size:12px;">({{.TierLabel}})</span>{{end}}</li>
          {{end}}
        </ul>
      </div>

      {{if gt .AttachmentsCount 0}}
      <p style="margin:0 0 20px;font-size:13px;color:#334155;">Os convites em PNG com QR Code estão anexados a este e-mail ({{.AttachmentsCount}} anexo(s)).</p>
      {{end}}

      <div style="text-align:center;margin:24px 0 12px;">
        <a href="{{.OrderURL}}" style="display:inline-block;background:#040d2a;color:#ffffff;text-decoration:none;font-weight:600;font-size:14px;padding:12px 24px;border-radius:8px;">Ver e baixar meus ingressos</a>
      </div>

      {{if .ClaimURL}}
      <p style="margin:18px 0 0;font-size:12px;color:#64748b;text-align:center;">
        Quer salvar este pedido em uma conta Entriq? <a href="{{.ClaimURL}}" style="color:#045cff;">Vincular à minha conta</a>
      </p>
      {{end}}
    </div>
  </div>
</body>
</html>`))

var recoveryEmailHTMLTmpl = template.Must(template.New("recovery_email").Parse(`<!DOCTYPE html>
<html lang="pt-BR">
<head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:24px;background:#f4f6fb;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#0f172a;">
  <div style="max-width:580px;margin:0 auto;background:#ffffff;border:1px solid #d6e0f0;border-radius:12px;overflow:hidden;">
    <div style="background:#040d2a;padding:24px 28px;color:#ffffff;">
      <div style="font-size:11px;letter-spacing:0.12em;text-transform:uppercase;color:#a4d8ff;font-weight:700;">ENTRIQ · SEUS INGRESSOS</div>
      <h1 style="margin:8px 0 0;font-size:20px;">Links dos seus pedidos confirmados</h1>
    </div>
    <div style="padding:28px;">
      <p style="margin:0 0 16px;font-size:14px;color:#475569;">Encontramos os seguintes pedidos confirmados para este e-mail:</p>
      {{range .Orders}}
      <div style="border:1px solid #e2e8f0;border-radius:8px;padding:14px 16px;margin-bottom:12px;">
        <div style="font-weight:700;font-size:15px;">{{.PartyName}}</div>
        <div style="font-size:13px;color:#64748b;margin-top:4px;">{{.Quantity}} ingresso(s) · {{.TotalBRL}}{{if .EventDate}} · {{.EventDate}}{{end}}</div>
        <div style="margin-top:10px;">
          <a href="{{.OrderURL}}" style="display:inline-block;background:#040d2a;color:#ffffff;text-decoration:none;font-size:13px;font-weight:600;padding:8px 16px;border-radius:6px;">Abrir ingressos</a>
        </div>
      </div>
      {{end}}
    </div>
  </div>
</body>
</html>`))

func RenderOrderConfirmationEmail(data OrderEmailData) (subject, htmlBody, textBody string, err error) {
	subject = fmt.Sprintf("Seus ingressos para %s - Entriq", sanitizeHeader(data.PartyName))
	var htmlBuf bytes.Buffer
	if err = orderEmailHTMLTmpl.Execute(&htmlBuf, data); err != nil {
		return "", "", "", err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Seus ingressos para %s estão confirmados!\n\n", data.PartyName)
	for _, g := range data.Guests {
		if g.TierLabel != "" {
			fmt.Fprintf(&text, "- %s (%s)\n", g.Name, g.TierLabel)
		} else {
			fmt.Fprintf(&text, "- %s\n", g.Name)
		}
	}
	fmt.Fprintf(&text, "\nTotal: %s\nAcesse seus ingressos em: %s\n", data.TotalBRL, data.OrderURL)
	if data.ClaimURL != "" {
		fmt.Fprintf(&text, "Vincular à sua conta Entriq: %s\n", data.ClaimURL)
	}
	return subject, htmlBuf.String(), text.String(), nil
}

func RenderRecoveryEmail(data RecoveryEmailData) (subject, htmlBody, textBody string, err error) {
	subject = "Seus ingressos na Entriq"
	var htmlBuf bytes.Buffer
	if err = recoveryEmailHTMLTmpl.Execute(&htmlBuf, data); err != nil {
		return "", "", "", err
	}
	var text strings.Builder
	text.WriteString("Pedidos confirmados encontrados na Entriq:\n\n")
	for _, o := range data.Orders {
		fmt.Fprintf(&text, "- %s (%d ingresso(s), %s): %s\n", o.PartyName, o.Quantity, o.TotalBRL, o.OrderURL)
	}
	return subject, htmlBuf.String(), text.String(), nil
}

type AuthCodeEmailData struct {
	Title       string
	Description string
	Code        string
	Minutes     int
}

var authCodeEmailHTMLTmpl = template.Must(template.New("auth_code_email").Parse(`<!DOCTYPE html>
<html lang="pt-BR">
<head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"></head>
<body style="margin:0;padding:24px;background:#f4f6fb;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#0f172a;">
  <div style="max-width:520px;margin:0 auto;background:#ffffff;border:1px solid #d6e0f0;border-radius:12px;overflow:hidden;">
    <div style="background:#040d2a;padding:22px 26px;color:#ffffff;">
      <div style="font-size:11px;letter-spacing:0.12em;text-transform:uppercase;color:#a4d8ff;font-weight:700;">ENTRIQ · VERIFICAÇÃO DE SEGURANÇA</div>
      <h1 style="margin:8px 0 0;font-size:20px;">{{.Title}}</h1>
    </div>
    <div style="padding:26px;">
      <p style="margin:0 0 18px;font-size:14px;color:#475569;">{{.Description}}</p>
      <div style="background:#f8fafc;border:1px solid #d6e0f0;border-radius:10px;padding:18px;text-align:center;margin:20px 0;">
        <div style="font-family:'SFMono-Regular',Consolas,monospace;font-size:32px;font-weight:700;letter-spacing:0.25em;color:#040d2a;">{{.Code}}</div>
      </div>
      <p style="margin:0;font-size:12px;color:#64748b;">Este código expira em {{.Minutes}} minutos. Se você não solicitou esta ação, ignore este e-mail.</p>
    </div>
  </div>
</body>
</html>`))

func RenderAuthCodeEmail(purpose, code string) (subject, htmlBody, textBody string, err error) {
	data := AuthCodeEmailData{
		Code:    code,
		Minutes: 15,
	}
	if purpose == "password_reset" {
		subject = "Código para redefinir sua senha - Entriq"
		data.Title = "Redefinição de senha"
		data.Description = "Use o código de 6 dígitos abaixo para criar uma nova senha na Entriq:"
	} else {
		subject = "Código de verificação de conta - Entriq"
		data.Title = "Confirme seu e-mail"
		data.Description = "Use o código de 6 dígitos abaixo para concluir a criação da sua conta na Entriq:"
	}
	var htmlBuf bytes.Buffer
	if err = authCodeEmailHTMLTmpl.Execute(&htmlBuf, data); err != nil {
		return "", "", "", err
	}
	textBody = fmt.Sprintf("%s\n\nCódigo: %s\n\nEste código expira em 15 minutos.", data.Description, code)
	return subject, htmlBuf.String(), textBody, nil
}
