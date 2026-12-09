package mediaclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

type Client struct {
	baseURL       string
	internalToken string
	httpClient    *http.Client
}

func New(baseURL, internalToken string) *Client {
	return &Client{
		baseURL:       baseURL,
		internalToken: internalToken,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

type renderInviteRequest struct {
	QRData      string  `json:"qr_data"`
	GuestName   string  `json:"guest_name"`
	PartyName   string  `json:"party_name"`
	FontName    string  `json:"font_name"`
	TicketLabel *string `json:"ticket_label,omitempty"`
	LogoBase64  *string `json:"logo_base64,omitempty"`
}

type guestRowPayload struct {
	Name          string   `json:"name"`
	PaymentStatus string   `json:"payment_status"`
	PurchasePrice *float64 `json:"purchase_price"`
	PurchasedBy   *string  `json:"purchased_by"`
	Entered       bool     `json:"entered"`
	CheckInTime   string   `json:"check_in_time"`
	AddedBy       string   `json:"added_by"`
	TicketTier    *string  `json:"ticket_tier,omitempty"`
}

type renderPDFRequest struct {
	PartyName string            `json:"party_name"`
	Stats     models.PartyStats `json:"stats"`
	Guests    []guestRowPayload `json:"guests"`
}

type convertImageRequest struct {
	ImageBase64 string `json:"image_base64"`
}

// Health checks the media service readiness endpoint.
func (c *Client) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("media health check: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("media health check returned %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) RenderInvite(ctx context.Context, qrData, guestName, partyName, fontName string, logoBytes []byte) ([]byte, error) {
	return c.RenderInviteWithTier(ctx, qrData, guestName, partyName, fontName, "", logoBytes)
}

func (c *Client) RenderInviteWithTier(ctx context.Context, qrData, guestName, partyName, fontName, ticketLabel string, logoBytes []byte) ([]byte, error) {
	reqBody := renderInviteRequest{
		QRData:    qrData,
		GuestName: guestName,
		PartyName: partyName,
		FontName:  fontName,
	}
	if ticketLabel != "" {
		reqBody.TicketLabel = &ticketLabel
	}
	if len(logoBytes) > 0 {
		enc := base64.StdEncoding.EncodeToString(logoBytes)
		reqBody.LogoBase64 = &enc
	}
	return c.postBytes(ctx, "/render/invite", reqBody)
}

func (c *Client) RenderPDF(ctx context.Context, partyName string, stats models.PartyStats, guests []models.Guest, loc *time.Location) ([]byte, error) {
	rows := make([]guestRowPayload, 0, len(guests))
	for _, g := range guests {
		rows = append(rows, guestRowPayload{
			Name:          g.Name,
			PaymentStatus: g.PaymentStatus,
			PurchasePrice: g.PurchasePriceFloat(),
			PurchasedBy:   g.PurchasedByUsername,
			Entered:       g.Entered,
			CheckInTime:   g.CheckInTimeStr(loc),
			AddedBy:       g.AddedByUsername,
			TicketTier:    g.TicketTierName,
		})
	}
	return c.postBytes(ctx, "/render/pdf", renderPDFRequest{
		PartyName: partyName,
		Stats:     stats,
		Guests:    rows,
	})
}

func (c *Client) ConvertImage(ctx context.Context, raw []byte) ([]byte, error) {
	return c.postBytes(ctx, "/convert/image", convertImageRequest{
		ImageBase64: base64.StdEncoding.EncodeToString(raw),
	})
}

func (c *Client) postBytes(ctx context.Context, path string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.internalToken != "" {
		req.Header.Set("X-Internal-Token", c.internalToken)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("media service call %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 25*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("media service %s returned %d: %s", path, resp.StatusCode, string(body))
	}
	return body, nil
}
