package models

import "time"

type User struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	PasswordHash string  `json:"-"`
	Email        string  `json:"email"`
	TaxID        *string `json:"tax_id,omitempty"`
	Cellphone    *string `json:"cellphone,omitempty"`
}

type MercadoPagoAccount struct {
	ID                    int64     `json:"id"`
	UserID                int64     `json:"user_id"`
	MPUserID              string    `json:"mp_user_id"`
	MPEmail               *string   `json:"mp_email,omitempty"`
	MPNickname            *string   `json:"mp_nickname,omitempty"`
	PublicKey             *string   `json:"public_key,omitempty"`
	AccessTokenEncrypted  string    `json:"-"`
	RefreshTokenEncrypted string    `json:"-"`
	Scope                 *string   `json:"scope,omitempty"`
	LiveMode              bool      `json:"live_mode"`
	TokenExpiresAt        time.Time `json:"token_expires_at"`
	IsActive              bool      `json:"is_active"`
	ConnectedAt           time.Time `json:"connected_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (a MercadoPagoAccount) Label() string {
	if a.MPEmail != nil && *a.MPEmail != "" {
		return *a.MPEmail
	}
	if a.MPNickname != nil && *a.MPNickname != "" {
		return *a.MPNickname
	}
	return "ID " + a.MPUserID
}

type Party struct {
	ID                  int64      `json:"id"`
	Name                string     `json:"name"`
	PartyCode           string     `json:"party_code"`
	CreatedAt           time.Time  `json:"created_at"`
	UserID              int64      `json:"user_id"`
	LogoFilename        *string    `json:"logo_filename,omitempty"`
	ShareableLinkID     string     `json:"shareable_link_id"`
	PublicDescription   *string    `json:"public_description,omitempty"`
	ShowGuestCount      bool       `json:"show_guest_count"`
	ShareCode           string     `json:"share_code"`
	TicketPriceCents    int64      `json:"ticket_price_cents"`
	AllowPublicPurchase bool       `json:"allow_public_purchase"`
	Location            *string    `json:"location,omitempty"`
	EventDate           *time.Time `json:"event_date,omitempty"`
	EventTime           *string    `json:"event_time,omitempty"`
	InviteFont          string     `json:"invite_font"`
}

func (p Party) TicketPriceFloat() float64 {
	return float64(p.TicketPriceCents) / 100.0
}

func (p Party) FormattedDate() string {
	if p.EventDate == nil {
		return ""
	}
	return p.EventDate.Format("02/01/2006")
}

func (p Party) EventDateISO() string {
	if p.EventDate == nil {
		return ""
	}
	return p.EventDate.Format("2006-01-02")
}

func (p Party) FormattedTime() string {
	if p.EventTime == nil || len(*p.EventTime) < 5 {
		return ""
	}
	return (*p.EventTime)[:5]
}

type Guest struct {
	ID                    int64      `json:"id"`
	Name                  string     `json:"name"`
	QRHash                string     `json:"qr_hash"`
	Entered               bool       `json:"entered"`
	CheckInTime           *time.Time `json:"check_in_time,omitempty"`
	PartyID               int64      `json:"party_id"`
	AddedByUserID         int64      `json:"added_by_user_id"`
	AddedByUsername       string     `json:"added_by,omitempty"`
	PaymentStatus         string     `json:"payment_status"`
	PaymentProvider       string     `json:"payment_provider"`
	PaymentChargeID       *string    `json:"payment_charge_id,omitempty"`
	PaymentToken          *string    `json:"payment_token,omitempty"`
	PixQRCodeFilename     *string    `json:"pix_qr_code_filename,omitempty"`
	PixEMVCode            *string    `json:"pix_emv_code,omitempty"`
	PixCreatedAt          *time.Time `json:"pix_created_at,omitempty"`
	PixExpiresAt          *time.Time `json:"pix_expires_at,omitempty"`
	PaymentTicketURL      *string    `json:"payment_ticket_url,omitempty"`
	PaymentIdempotencyKey *string    `json:"payment_idempotency_key,omitempty"`
	PurchaseLinkID        *string    `json:"purchase_link_id,omitempty"`
	PurchasedByUserID     *int64     `json:"purchased_by_user_id,omitempty"`
	PurchasedByUsername   *string    `json:"purchased_by,omitempty"`
	PurchasePriceCents    *int64     `json:"purchase_price_cents,omitempty"`
}

func (g Guest) CheckInTimeStr(loc *time.Location) string {
	if g.CheckInTime == nil {
		return "N/A"
	}
	return g.CheckInTime.In(loc).Format("02/01/2006 15:04:05")
}

func (g Guest) PurchasePriceFloat() *float64 {
	if g.PurchasePriceCents == nil {
		return nil
	}
	v := float64(*g.PurchasePriceCents) / 100.0
	return &v
}

type PartyStats struct {
	TotalInvited      int64   `json:"total_invited"`
	TotalPaidTickets  int64   `json:"total_paid_tickets"`
	EnteredCount      int64   `json:"entered_count"`
	NotEnteredCount   int64   `json:"not_entered_count"`
	PercentageEntered float64 `json:"percentage_entered"`
	TotalRevenue      float64 `json:"total_revenue"`
}
