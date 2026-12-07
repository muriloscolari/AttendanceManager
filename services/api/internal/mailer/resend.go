package mailer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type ResendSender struct {
	apiKey     string
	from       string
	baseURL    string
	httpClient *http.Client
}

func NewResendSender(apiKey, from string) *ResendSender {
	return &ResendSender{
		apiKey:  strings.TrimSpace(apiKey),
		from:    sanitizeHeader(from),
		baseURL: "https://api.resend.com",
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (s *ResendSender) SetBaseURL(u string) {
	s.baseURL = strings.TrimRight(u, "/")
}

func (s *ResendSender) Enabled() bool {
	return s.apiKey != "" && s.from != ""
}

type resendAttachment struct {
	Filename    string `json:"filename"`
	Content     string `json:"content"`
	ContentType string `json:"content_type,omitempty"`
}

func (s *ResendSender) Send(ctx context.Context, msg Message) error {
	to := sanitizeHeader(msg.To)
	if to == "" {
		return errors.New("recipient email is required")
	}
	payload := map[string]any{
		"from":    s.from,
		"to":      []string{to},
		"subject": sanitizeHeader(msg.Subject),
		"html":    msg.HTML,
	}
	if msg.Text != "" {
		payload["text"] = msg.Text
	}
	if len(msg.Attachments) > 0 {
		atts := make([]resendAttachment, 0, len(msg.Attachments))
		for _, a := range msg.Attachments {
			atts = append(atts, resendAttachment{
				Filename:    sanitizeHeader(a.Filename),
				Content:     base64.StdEncoding.EncodeToString(a.Content),
				ContentType: a.ContentType,
			})
		}
		payload["attachments"] = atts
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/emails", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("resend send: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("resend status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
