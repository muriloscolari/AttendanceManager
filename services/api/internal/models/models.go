package models

import (
	"strings"
	"time"
)

type User struct {
	ID                    int64      `json:"id"`
	Username              string     `json:"username"`
	FirstName             string     `json:"first_name"`
	LastName              string     `json:"last_name"`
	PasswordHash          string     `json:"-"`
	Email                 string     `json:"email"`
	GoogleSub             *string    `json:"-"`
	TaxID                 *string    `json:"tax_id,omitempty"`
	Cellphone             *string    `json:"cellphone,omitempty"`
	EmailVerifiedAt       *time.Time `json:"email_verified_at,omitempty"`
	TokenVersion          int64      `json:"-"`
	CreatedAt             time.Time  `json:"created_at"`
	OnboardingCompletedAt *time.Time `json:"onboarding_completed_at,omitempty"`
}

// DisplayName is the public name shown across the app. It falls back to the
// legacy username for accounts created before the first/last name migration.
func (u User) DisplayName() string {
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" {
		return name
	}
	return u.Username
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
	MaxGuests           *int       `json:"max_guests,omitempty"`
	SalesPaused         bool       `json:"sales_paused"`
	SalesPausedUntil    *time.Time `json:"sales_paused_until,omitempty"`
}

// SalesPausedAt reports whether ticket sales are paused at the given instant.
// A pause with no deadline is indefinite; a past deadline is treated as open.
func (p Party) SalesPausedAt(now time.Time) bool {
	if !p.SalesPaused {
		return false
	}
	return p.SalesPausedUntil == nil || p.SalesPausedUntil.After(now)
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
	OrderID               *int64     `json:"order_id,omitempty"`
	TicketTierID          *int64     `json:"ticket_tier_id,omitempty"`
	TicketTierName        *string    `json:"ticket_tier_name,omitempty"`
	ServiceFeeCents       *int64     `json:"service_fee_cents,omitempty"`
	PlatformFeeCents      *int64     `json:"platform_fee_cents,omitempty"`
	PixFeeCents           *int64     `json:"pix_fee_cents,omitempty"`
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

type TicketOrder struct {
	ID                    int64      `json:"id"`
	PartyID               int64      `json:"party_id"`
	BuyerUserID           *int64     `json:"buyer_user_id,omitempty"`
	BuyerName             *string    `json:"buyer_name,omitempty"`
	BuyerEmail            *string    `json:"buyer_email,omitempty"`
	BuyerTaxID            *string    `json:"buyer_tax_id,omitempty"`
	BuyerCellphone        *string    `json:"buyer_cellphone,omitempty"`
	PublicToken           string     `json:"public_token"`
	ManageToken           *string    `json:"-"`
	Quantity              int        `json:"quantity"`
	UnitPriceCents        int64      `json:"unit_price_cents"`
	SubtotalCents         int64      `json:"subtotal_cents"`
	DiscountCents         int64      `json:"discount_cents"`
	TotalPriceCents       int64      `json:"total_price_cents"`
	CouponID              *int64     `json:"coupon_id,omitempty"`
	CouponCodeSnapshot    *string    `json:"coupon_code_snapshot,omitempty"`
	PromoterNameSnapshot  *string    `json:"promoter_name_snapshot,omitempty"`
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
	CreatedAt             time.Time  `json:"created_at"`
	PaidAt                *time.Time `json:"paid_at,omitempty"`
	EmailSentAt           *time.Time `json:"email_sent_at,omitempty"`
	ServiceFeeCents       *int64     `json:"service_fee_cents,omitempty"`
	PlatformFeeCents      *int64     `json:"platform_fee_cents,omitempty"`
	PixFeeCents           *int64     `json:"pix_fee_cents,omitempty"`
}

func (o TicketOrder) TotalPriceFloat() float64 {
	return float64(o.TotalPriceCents) / 100.0
}

func (o TicketOrder) SubtotalFloat() float64 {
	return float64(o.SubtotalCents) / 100.0
}

func (o TicketOrder) DiscountFloat() float64 {
	return float64(o.DiscountCents) / 100.0
}

type TicketOrderItem struct {
	ID               int64  `json:"id"`
	OrderID          int64  `json:"order_id"`
	TierID           *int64 `json:"tier_id,omitempty"`
	TierNameSnapshot string `json:"tier_name_snapshot"`
	UnitPriceCents   int64  `json:"unit_price_cents"`
	Quantity         int    `json:"quantity"`
}

const (
	TierStateOpen            = "open"
	TierStateScheduled       = "scheduled"
	TierStateWaitingPrevious = "waiting_previous"
	TierStateSoldOut         = "sold_out"
	TierStateEnded           = "ended"
	TierStateInactive        = "inactive"
)

type TicketTier struct {
	ID                   int64      `json:"id"`
	PartyID              int64      `json:"party_id"`
	Name                 string     `json:"name"`
	Description          *string    `json:"description,omitempty"`
	PriceCents           int64      `json:"price_cents"`
	MaxQuantity          *int       `json:"max_quantity,omitempty"`
	StartsAt             *time.Time `json:"starts_at,omitempty"`
	EndsAt               *time.Time `json:"ends_at,omitempty"`
	ActivatesAfterTierID *int64     `json:"activates_after_tier_id,omitempty"`
	SortOrder            int        `json:"sort_order"`
	IsActive             bool       `json:"is_active"`
	CreatedAt            time.Time  `json:"created_at"`
}

func (t TicketTier) PriceFloat() float64 {
	return float64(t.PriceCents) / 100.0
}

type TicketTierStatus struct {
	TicketTier
	SoldCount         int    `json:"sold_count"`
	Remaining         *int   `json:"remaining,omitempty"`
	AvailabilityState string `json:"availability_state"`
}

const (
	DiscountNone       = "none"
	DiscountPercent    = "percent"
	DiscountFixedCents = "fixed_cents"
)

type PromoCoupon struct {
	ID           int64      `json:"id"`
	PartyID      int64      `json:"party_id"`
	Code         string     `json:"code"`
	PromoterName *string    `json:"promoter_name,omitempty"`
	DiscountType string     `json:"discount_type"`
	DiscountVal  int64      `json:"discount_value"`
	MaxUses      *int       `json:"max_uses,omitempty"`
	StartsAt     *time.Time `json:"starts_at,omitempty"`
	EndsAt       *time.Time `json:"ends_at,omitempty"`
	IsActive     bool       `json:"is_active"`
	CreatedAt    time.Time  `json:"created_at"`
	TierIDs      []int64    `json:"tier_ids,omitempty"`
	UsedCount    int        `json:"used_count"`
}

type CouponStats struct {
	CouponID      int64   `json:"coupon_id"`
	Code          string  `json:"code"`
	PromoterName  string  `json:"promoter_name"`
	DiscountType  string  `json:"discount_type"`
	DiscountValue int64   `json:"discount_value"`
	OrdersCount   int     `json:"orders_count"`
	TicketsSold   int     `json:"tickets_sold"`
	DiscountCents int64   `json:"discount_cents"`
	RevenueCents  int64   `json:"revenue_cents"`
	RevenueFloat  float64 `json:"revenue"`
}

type PartyStats struct {
	TotalInvited           int64   `json:"total_invited"`
	TotalPaidTickets       int64   `json:"total_paid_tickets"`
	EnteredCount           int64   `json:"entered_count"`
	NotEnteredCount        int64   `json:"not_entered_count"`
	PercentageEntered      float64 `json:"percentage_entered"`
	TotalRevenue           float64 `json:"total_revenue"`
	TotalRevenueCents      int64   `json:"total_revenue_cents"`
	TotalServiceFeesCents  int64   `json:"total_service_fees_cents"`
	TotalPlatformFeesCents int64   `json:"total_platform_fees_cents"`
	TotalPixFeesCents      int64   `json:"total_pix_fees_cents"`
	TotalGrossChargedCents int64   `json:"total_gross_charged_cents"`
	TotalServiceFees       float64 `json:"total_service_fees"`
	EffectiveFeePercent    float64 `json:"effective_fee_percent"`
}
