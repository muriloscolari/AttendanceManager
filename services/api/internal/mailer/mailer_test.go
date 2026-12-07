package mailer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
)

func TestNewFromConfig(t *testing.T) {
	if s := NewFromConfig(config.Config{}); s.Enabled() {
		t.Fatal("expected noop sender when EMAIL_PROVIDER is empty")
	}
	sResend := NewFromConfig(config.Config{
		EmailProvider: "resend",
		ResendAPIKey:  "re_test",
		EmailFrom:     "Entriq <noreply@entriq.me>",
	})
	if !sResend.Enabled() {
		t.Fatal("expected resend sender to be enabled")
	}
	sSMTP := NewFromConfig(config.Config{
		EmailProvider: "smtp",
		SMTPHost:      "smtp.example.com",
		SMTPPort:      587,
		EmailFrom:     "noreply@entriq.me",
	})
	if !sSMTP.Enabled() {
		t.Fatal("expected smtp sender to be enabled")
	}
}

func TestResendSenderSend(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"email_123"}`))
	}))
	defer srv.Close()

	sender := NewResendSender("re_secret", "Entriq <noreply@entriq.me>")
	sender.SetBaseURL(srv.URL)

	err := sender.Send(context.Background(), Message{
		To:      "buyer@example.com",
		Subject: "Seus ingressos",
		HTML:    "<p>Olá</p>",
		Text:    "Olá",
		Attachments: []Attachment{
			{Filename: "ingresso.png", ContentType: "image/png", Content: []byte("PNG")},
		},
	})
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if gotAuth != "Bearer re_secret" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	atts, ok := gotBody["attachments"].([]any)
	if !ok || len(atts) != 1 {
		t.Fatalf("expected 1 attachment, got %#v", gotBody["attachments"])
	}
}

func TestBuildMIMEMessageSanitizesHeadersAndIncludesAttachments(t *testing.T) {
	raw, err := BuildMIMEMessage("Entriq <noreply@entriq.me>\r\nBcc: evil@evil.com", Message{
		To:      "buyer@example.com\nCc: bad@evil.com",
		Subject: "Ingressos\r\nX-Injected: yes",
		HTML:    "<p>Teste</p>",
		Text:    "Teste",
		Attachments: []Attachment{
			{Filename: "invite.png", ContentType: "image/png", Content: []byte("hello-png")},
		},
	})
	if err != nil {
		t.Fatalf("build mime: %v", err)
	}
	s := string(raw)
	if strings.Contains(s, "\nBcc:") || strings.Contains(s, "\nCc:") || strings.Contains(s, "\nX-Injected:") {
		t.Fatalf("header injection leaked into MIME message:\n%s", s)
	}
	if !strings.Contains(s, `Content-Disposition: attachment; filename="invite.png"`) {
		t.Fatalf("missing attachment header in MIME message")
	}
}

func TestRenderOrderConfirmationEmailEscapesHTML(t *testing.T) {
	subj, htmlBody, textBody, err := RenderOrderConfirmationEmail(OrderEmailData{
		BuyerName:         "<script>alert(1)</script>",
		PartyName:         "Festa & Som",
		TotalBRL:          "R$ 50,00",
		OrderURL:          "https://entriq.me/show_ticket_order/abc",
		ClaimURL:          "https://entriq.me/tickets/claim/abc?sig=xyz",
		AttachmentsCount:  1,
		TotalTicketsCount: 1,
		Items:             []OrderEmailItem{{Label: "VIP", Quantity: 1, PriceBRL: "R$ 50,00"}},
		Guests:            []OrderEmailGuest{{Name: "Ana", TierLabel: "VIP"}},
	})
	if err != nil {
		t.Fatalf("render email: %v", err)
	}
	if !strings.Contains(subj, "Festa & Som") {
		t.Fatalf("unexpected subject: %q", subj)
	}
	if strings.Contains(htmlBody, "<script>alert(1)</script>") {
		t.Fatal("expected HTML escaping on BuyerName")
	}
	if !strings.Contains(textBody, "https://entriq.me/show_ticket_order/abc") {
		t.Fatal("expected order URL in plain text body")
	}
}
