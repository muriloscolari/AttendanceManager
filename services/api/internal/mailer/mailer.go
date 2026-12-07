package mailer

import (
	"context"
	"strings"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
)

type Attachment struct {
	Filename    string
	ContentType string
	Content     []byte
}

type Message struct {
	To          string
	Subject     string
	HTML        string
	Text        string
	Attachments []Attachment
}

type Sender interface {
	Enabled() bool
	Send(ctx context.Context, msg Message) error
}

type NoopSender struct{}

func (NoopSender) Enabled() bool { return false }

func (NoopSender) Send(_ context.Context, _ Message) error { return nil }

func NewFromConfig(cfg config.Config) Sender {
	switch strings.ToLower(strings.TrimSpace(cfg.EmailProvider)) {
	case "resend":
		if cfg.ResendAPIKey == "" || cfg.EmailFrom == "" {
			return NoopSender{}
		}
		return NewResendSender(cfg.ResendAPIKey, cfg.EmailFrom)
	case "smtp":
		if cfg.SMTPHost == "" || cfg.EmailFrom == "" {
			return NoopSender{}
		}
		return NewSMTPSender(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.EmailFrom)
	default:
		return NoopSender{}
	}
}

func sanitizeHeader(v string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(strings.TrimSpace(v))
}
