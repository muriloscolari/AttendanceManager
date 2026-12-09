package repository

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

var (
	ErrNotFound         = errors.New("not found")
	ErrCapacityExceeded = errors.New("guest capacity exceeded")
)

type Repo struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

// Ping verifies that the database connection is usable.
func (r *Repo) Ping(ctx context.Context) error {
	return r.pool.Ping(ctx)
}

// --- Users ---

const userSelectCols = `id, COALESCE(username, ''), COALESCE(first_name, ''), COALESCE(last_name, ''),
	COALESCE(password_hash, ''), email, google_sub, tax_id, cellphone, email_verified_at, token_version,
	created_at, onboarding_completed_at`

func scanUser(row pgx.Row) (*models.User, error) {
	var u models.User
	err := row.Scan(&u.ID, &u.Username, &u.FirstName, &u.LastName, &u.PasswordHash, &u.Email, &u.GoogleSub, &u.TaxID, &u.Cellphone, &u.EmailVerifiedAt, &u.TokenVersion, &u.CreatedAt, &u.OnboardingCompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *Repo) MarkOnboardingCompleted(ctx context.Context, userID int64) error {
	const q = `UPDATE "user" SET onboarding_completed_at = COALESCE(onboarding_completed_at, NOW()) WHERE id = $1`
	_, err := r.pool.Exec(ctx, q, userID)
	return err
}

func (r *Repo) GetUserByID(ctx context.Context, id int64) (*models.User, error) {
	q := `SELECT ` + userSelectCols + ` FROM "user" WHERE id = $1`
	return scanUser(r.pool.QueryRow(ctx, q, id))
}

func (r *Repo) GetUserByEmail(ctx context.Context, email string) (*models.User, error) {
	q := `SELECT ` + userSelectCols + ` FROM "user" WHERE email = $1`
	return scanUser(r.pool.QueryRow(ctx, q, email))
}

func (r *Repo) GetUserByUsername(ctx context.Context, username string) (*models.User, error) {
	q := `SELECT ` + userSelectCols + ` FROM "user" WHERE username = $1`
	return scanUser(r.pool.QueryRow(ctx, q, username))
}

func (r *Repo) CreateUser(ctx context.Context, firstName, lastName, email, passwordHash string) (*models.User, error) {
	const q = `INSERT INTO "user" (first_name, last_name, email, password_hash)
		VALUES ($1, $2, $3, $4) RETURNING id`
	var id int64
	if err := r.pool.QueryRow(ctx, q, firstName, lastName, email, passwordHash).Scan(&id); err != nil {
		return nil, err
	}
	return &models.User{ID: id, FirstName: firstName, LastName: lastName, Email: email, PasswordHash: passwordHash}, nil
}

func (r *Repo) GetUserByGoogleSub(ctx context.Context, googleSub string) (*models.User, error) {
	q := `SELECT ` + userSelectCols + ` FROM "user" WHERE google_sub = $1`
	return scanUser(r.pool.QueryRow(ctx, q, googleSub))
}

func (r *Repo) CreateGoogleUser(ctx context.Context, firstName, lastName, email, googleSub string) (*models.User, error) {
	const q = `INSERT INTO "user" (first_name, last_name, email, google_sub, email_verified_at)
		VALUES ($1, $2, $3, $4, NOW()) RETURNING id, email_verified_at`
	var id int64
	var verifiedAt time.Time
	if err := r.pool.QueryRow(ctx, q, firstName, lastName, email, googleSub).Scan(&id, &verifiedAt); err != nil {
		return nil, err
	}
	sub := googleSub
	return &models.User{
		ID:              id,
		FirstName:       firstName,
		LastName:        lastName,
		Email:           email,
		GoogleSub:       &sub,
		EmailVerifiedAt: &verifiedAt,
	}, nil
}

func (r *Repo) MarkUserEmailVerified(ctx context.Context, userID int64) error {
	const q = `UPDATE "user" SET email_verified_at = COALESCE(email_verified_at, NOW()) WHERE id = $1`
	_, err := r.pool.Exec(ctx, q, userID)
	return err
}

func (r *Repo) LinkGoogleAccount(ctx context.Context, userID int64, googleSub string, clearPassword bool) error {
	var q string
	if clearPassword {
		q = `UPDATE "user" SET google_sub = $1, email_verified_at = NOW(), password_hash = '' WHERE id = $2`
	} else {
		q = `UPDATE "user" SET google_sub = $1, email_verified_at = COALESCE(email_verified_at, NOW()) WHERE id = $2`
	}
	_, err := r.pool.Exec(ctx, q, googleSub, userID)
	return err
}

func (r *Repo) IsTaxIDUsedByOther(ctx context.Context, taxID string, excludeUserID int64) (bool, error) {
	const q = `SELECT EXISTS(SELECT 1 FROM "user" WHERE tax_id = $1 AND id <> $2)`
	var exists bool
	err := r.pool.QueryRow(ctx, q, taxID, excludeUserID).Scan(&exists)
	return exists, err
}

func (r *Repo) UpdateUserProfile(ctx context.Context, userID int64, taxID, cellphone string) error {
	const q = `UPDATE "user" SET tax_id = $1, cellphone = $2 WHERE id = $3`
	_, err := r.pool.Exec(ctx, q, taxID, cellphone, userID)
	return err
}

func (r *Repo) UpdateUserName(ctx context.Context, userID int64, firstName, lastName string) error {
	const q = `UPDATE "user" SET first_name = $1, last_name = $2 WHERE id = $3`
	_, err := r.pool.Exec(ctx, q, firstName, lastName, userID)
	return err
}

// --- Parties ---

const partySelectCols = `id, name, party_code, created_at, user_id, logo_filename, shareable_link_id,
	public_description, show_guest_count, share_code, COALESCE(ticket_price_cents, ROUND(ticket_price * 100)::BIGINT),
	allow_public_purchase, location, event_date, event_time::text, invite_font,
	max_guests, sales_paused, sales_paused_until`

func scanParty(row pgx.Row) (*models.Party, error) {
	var p models.Party
	err := row.Scan(
		&p.ID, &p.Name, &p.PartyCode, &p.CreatedAt, &p.UserID, &p.LogoFilename,
		&p.ShareableLinkID, &p.PublicDescription, &p.ShowGuestCount, &p.ShareCode,
		&p.TicketPriceCents, &p.AllowPublicPurchase, &p.Location, &p.EventDate,
		&p.EventTime, &p.InviteFont, &p.MaxGuests, &p.SalesPaused, &p.SalesPausedUntil,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *Repo) CreateParty(ctx context.Context, name string, ownerID int64) (*models.Party, error) {
	partyCode, err := r.generateUniqueCode(ctx, "party", "party_code", 6, upperAlphaNum)
	if err != nil {
		return nil, err
	}
	shareCode, err := r.generateUniqueCode(ctx, "party", "share_code", 8, upperAlphaNum)
	if err != nil {
		return nil, err
	}
	linkID := randomURLSafe(12)

	q := fmt.Sprintf(`
		INSERT INTO party (name, user_id, party_code, share_code, shareable_link_id, created_at, show_guest_count, ticket_price, ticket_price_cents, allow_public_purchase, invite_font)
		VALUES ($1, $2, $3, $4, $5, NOW(), TRUE, 0.0, 0, FALSE, 'Montserrat-Regular')
		RETURNING %s`, partySelectCols)
	return scanParty(r.pool.QueryRow(ctx, q, name, ownerID, partyCode, shareCode, linkID))
}

func (r *Repo) GetPartyByID(ctx context.Context, id int64) (*models.Party, error) {
	q := fmt.Sprintf(`SELECT %s FROM party WHERE id = $1`, partySelectCols)
	return scanParty(r.pool.QueryRow(ctx, q, id))
}

func (r *Repo) GetPartyByCode(ctx context.Context, code string) (*models.Party, error) {
	q := fmt.Sprintf(`SELECT %s FROM party WHERE party_code = $1`, partySelectCols)
	return scanParty(r.pool.QueryRow(ctx, q, code))
}

func (r *Repo) GetPartyByShareCode(ctx context.Context, shareCode string) (*models.Party, error) {
	q := fmt.Sprintf(`SELECT %s FROM party WHERE share_code = $1`, partySelectCols)
	return scanParty(r.pool.QueryRow(ctx, q, shareCode))
}

func (r *Repo) GetPartyByShareableLink(ctx context.Context, linkID string) (*models.Party, error) {
	q := fmt.Sprintf(`SELECT %s FROM party WHERE shareable_link_id = $1`, partySelectCols)
	return scanParty(r.pool.QueryRow(ctx, q, linkID))
}

func (r *Repo) ListOwnedParties(ctx context.Context, userID int64) ([]models.Party, error) {
	q := fmt.Sprintf(`SELECT %s FROM party WHERE user_id = $1 ORDER BY id DESC`, partySelectCols)
	return r.queryParties(ctx, q, userID)
}

func (r *Repo) ListCollaboratedParties(ctx context.Context, userID int64) ([]models.Party, error) {
	q := `
		SELECT p.id, p.name, p.party_code, p.created_at, p.user_id, p.logo_filename, p.shareable_link_id,
			p.public_description, p.show_guest_count, p.share_code,
			COALESCE(p.ticket_price_cents, ROUND(p.ticket_price * 100)::BIGINT),
			p.allow_public_purchase, p.location, p.event_date, p.event_time::text, p.invite_font,
			p.max_guests, p.sales_paused, p.sales_paused_until
		FROM party p
		JOIN party_collaborators pc ON pc.party_id = p.id
		WHERE pc.user_id = $1
		ORDER BY p.id DESC`
	return r.queryParties(ctx, q, userID)
}

func (r *Repo) queryParties(ctx context.Context, q string, arg any) ([]models.Party, error) {
	rows, err := r.pool.Query(ctx, q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Party
	for rows.Next() {
		var p models.Party
		if err := rows.Scan(
			&p.ID, &p.Name, &p.PartyCode, &p.CreatedAt, &p.UserID, &p.LogoFilename,
			&p.ShareableLinkID, &p.PublicDescription, &p.ShowGuestCount, &p.ShareCode,
			&p.TicketPriceCents, &p.AllowPublicPurchase, &p.Location, &p.EventDate,
			&p.EventTime, &p.InviteFont, &p.MaxGuests, &p.SalesPaused, &p.SalesPausedUntil,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Repo) HasPartyAccess(ctx context.Context, party *models.Party, userID int64) (bool, error) {
	if party.UserID == userID {
		return true, nil
	}
	const q = `SELECT EXISTS(SELECT 1 FROM party_collaborators WHERE party_id = $1 AND user_id = $2)`
	var exists bool
	err := r.pool.QueryRow(ctx, q, party.ID, userID).Scan(&exists)
	return exists, err
}

func (r *Repo) AddCollaborator(ctx context.Context, partyID, userID int64) (bool, error) {
	const checkQ = `SELECT EXISTS(SELECT 1 FROM party_collaborators WHERE party_id = $1 AND user_id = $2)`
	var exists bool
	if err := r.pool.QueryRow(ctx, checkQ, partyID, userID).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	const insQ = `INSERT INTO party_collaborators (user_id, party_id) VALUES ($1, $2)`
	_, err := r.pool.Exec(ctx, insQ, userID, partyID)
	return err == nil, err
}

func (r *Repo) UpdatePartyDetails(
	ctx context.Context,
	partyID int64,
	name string,
	publicDesc, location *string,
	ticketPriceCents int64,
	allowPublic bool,
	eventDate *time.Time,
	eventTime *string,
	maxGuests *int,
) error {
	const q = `
		UPDATE party
		SET name = $1, public_description = $2, location = $3,
			ticket_price = $4, ticket_price_cents = $5,
			allow_public_purchase = $6, event_date = $7, event_time = $8::time,
			max_guests = $9
		WHERE id = $10`
	_, err := r.pool.Exec(ctx, q, name, publicDesc, location, float64(ticketPriceCents)/100.0, ticketPriceCents, allowPublic, eventDate, eventTime, maxGuests, partyID)
	return err
}

// UpdateSalesPause replaces the current sales pause state. A nil until means
// the pause is indefinite; paused=false clears any deadline.
func (r *Repo) UpdateSalesPause(ctx context.Context, partyID int64, paused bool, until *time.Time) error {
	const q = `UPDATE party SET sales_paused = $1, sales_paused_until = $2 WHERE id = $3`
	_, err := r.pool.Exec(ctx, q, paused, until, partyID)
	return err
}

func (r *Repo) ToggleGuestCount(ctx context.Context, partyID int64) (bool, error) {
	const q = `UPDATE party SET show_guest_count = NOT show_guest_count WHERE id = $1 RETURNING show_guest_count`
	var val bool
	err := r.pool.QueryRow(ctx, q, partyID).Scan(&val)
	return val, err
}

func (r *Repo) UpdatePartyFont(ctx context.Context, partyID int64, fontName string) error {
	const q = `UPDATE party SET invite_font = $1 WHERE id = $2`
	_, err := r.pool.Exec(ctx, q, fontName, partyID)
	return err
}

func (r *Repo) UpdatePartyLogo(ctx context.Context, partyID int64, filename string) error {
	const q = `UPDATE party SET logo_filename = $1 WHERE id = $2`
	_, err := r.pool.Exec(ctx, q, filename, partyID)
	return err
}

func (r *Repo) DeleteParty(ctx context.Context, partyID int64) error {
	const q = `DELETE FROM party WHERE id = $1`
	_, err := r.pool.Exec(ctx, q, partyID)
	return err
}

func (r *Repo) CountGuests(ctx context.Context, partyID int64) (int64, error) {
	var count int64
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM guest WHERE party_id = $1`, partyID).Scan(&count)
	return count, err
}

func (r *Repo) GetPartyStats(ctx context.Context, partyID int64) (models.PartyStats, error) {
	const q = `
		SELECT
			COUNT(*) AS total_invited,
			COUNT(*) FILTER (WHERE entered = TRUE) AS entered_count,
			COUNT(*) FILTER (WHERE payment_status = 'paid') AS total_paid_tickets,
			COALESCE(SUM(COALESCE(purchase_price_cents, ROUND(COALESCE(purchase_price, 0) * 100)::BIGINT)) FILTER (WHERE payment_status = 'paid'), 0) AS total_revenue_cents,
			COALESCE(SUM(COALESCE(service_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0) AS guest_service_fees_cents,
			COALESCE(SUM(COALESCE(platform_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0) AS guest_platform_fees_cents,
			COALESCE(SUM(COALESCE(pix_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0) AS guest_pix_fees_cents
		FROM guest
		WHERE party_id = $1`
	var s models.PartyStats
	var revCents, gSvc, gPlat, gPix int64
	if err := r.pool.QueryRow(ctx, q, partyID).Scan(&s.TotalInvited, &s.EnteredCount, &s.TotalPaidTickets, &revCents, &gSvc, &gPlat, &gPix); err != nil {
		return s, err
	}
	const qOrders = `
		SELECT
			COALESCE(SUM(COALESCE(service_fee_cents, 0)), 0),
			COALESCE(SUM(COALESCE(platform_fee_cents, 0)), 0),
			COALESCE(SUM(COALESCE(pix_fee_cents, 0)), 0)
		FROM ticket_order
		WHERE party_id = $1 AND payment_status = 'paid'`
	var oSvc, oPlat, oPix int64
	if err := r.pool.QueryRow(ctx, qOrders, partyID).Scan(&oSvc, &oPlat, &oPix); err != nil {
		return s, err
	}
	s.NotEnteredCount = s.TotalInvited - s.EnteredCount
	if s.TotalInvited > 0 {
		s.PercentageEntered = float64(int64((float64(s.EnteredCount)/float64(s.TotalInvited))*10000+0.5)) / 100.0
	}
	s.TotalRevenueCents = revCents
	s.TotalRevenue = float64(revCents) / 100.0
	s.TotalServiceFeesCents = gSvc + oSvc
	s.TotalPlatformFeesCents = gPlat + oPlat
	s.TotalPixFeesCents = gPix + oPix
	s.TotalGrossChargedCents = revCents + s.TotalServiceFeesCents
	s.TotalServiceFees = float64(s.TotalServiceFeesCents) / 100.0
	if revCents > 0 && s.TotalServiceFeesCents > 0 {
		s.EffectiveFeePercent = float64(int64((float64(s.TotalServiceFeesCents)/float64(revCents))*10000+0.5)) / 100.0
	}
	return s, nil
}

// --- Guests ---

const guestSelectCols = `g.id, g.name, g.qr_hash, g.entered, g.check_in_time, g.party_id, g.added_by_user_id,
	COALESCE(NULLIF(TRIM(COALESCE(au.first_name, '') || ' ' || COALESCE(au.last_name, '')), ''), au.username, 'N/A'),
	g.payment_status, g.payment_provider, g.payment_charge_id,
	g.payment_token, g.pix_qr_code_filename, g.pix_emv_code, g.pix_created_at, g.pix_expires_at,
	g.payment_ticket_url, g.payment_idempotency_key, g.purchase_link_id, g.purchased_by_user_id,
	COALESCE(NULLIF(TRIM(COALESCE(pu.first_name, '') || ' ' || COALESCE(pu.last_name, '')), ''), pu.username),
	COALESCE(g.purchase_price_cents, CASE WHEN g.purchase_price IS NOT NULL THEN ROUND(g.purchase_price * 100)::BIGINT END),
	g.order_id, g.ticket_tier_id, g.ticket_tier_name,
	g.service_fee_cents, g.platform_fee_cents, g.pix_fee_cents`

func scanGuest(row pgx.Row) (*models.Guest, error) {
	var g models.Guest
	err := row.Scan(
		&g.ID, &g.Name, &g.QRHash, &g.Entered, &g.CheckInTime, &g.PartyID, &g.AddedByUserID,
		&g.AddedByUsername, &g.PaymentStatus, &g.PaymentProvider, &g.PaymentChargeID,
		&g.PaymentToken, &g.PixQRCodeFilename, &g.PixEMVCode, &g.PixCreatedAt, &g.PixExpiresAt,
		&g.PaymentTicketURL, &g.PaymentIdempotencyKey, &g.PurchaseLinkID, &g.PurchasedByUserID,
		&g.PurchasedByUsername, &g.PurchasePriceCents,
		&g.OrderID, &g.TicketTierID, &g.TicketTierName,
		&g.ServiceFeeCents, &g.PlatformFeeCents, &g.PixFeeCents,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

type guestQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (r *Repo) checkCapacityTx(ctx context.Context, tx pgx.Tx, partyID int64, slots int) error {
	var maxGuests *int
	if err := tx.QueryRow(ctx, `SELECT max_guests FROM party WHERE id = $1 FOR UPDATE`, partyID).Scan(&maxGuests); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if maxGuests == nil {
		return nil
	}
	var used int
	const q = `
		SELECT COUNT(*) FROM guest
		WHERE party_id = $1
		  AND payment_status NOT IN ('failed', 'refunded')
		  AND NOT (payment_status IN ('pending', 'pending_owner_invite')
		           AND pix_expires_at IS NOT NULL AND pix_expires_at <= NOW())`
	if err := tx.QueryRow(ctx, q, partyID).Scan(&used); err != nil {
		return err
	}
	if used+slots > *maxGuests {
		return ErrCapacityExceeded
	}
	return nil
}

// GuestCapacity returns the configured limit and how many slots are currently
// occupied. A nil limit means the event has no cap.
func (r *Repo) GuestCapacity(ctx context.Context, partyID int64) (*int, int, error) {
	var maxGuests *int
	if err := r.pool.QueryRow(ctx, `SELECT max_guests FROM party WHERE id = $1`, partyID).Scan(&maxGuests); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	var used int
	const q = `
		SELECT COUNT(*) FROM guest
		WHERE party_id = $1
		  AND payment_status NOT IN ('failed', 'refunded')
		  AND NOT (payment_status IN ('pending', 'pending_owner_invite')
		           AND pix_expires_at IS NOT NULL AND pix_expires_at <= NOW())`
	if err := r.pool.QueryRow(ctx, q, partyID).Scan(&used); err != nil {
		return nil, 0, err
	}
	return maxGuests, used, nil
}

func (r *Repo) createFreeGuestRow(ctx context.Context, q guestQuerier, partyID, addedByID int64, name string, purchasedByID *int64, paymentStatus string, priceCents int64) (int64, error) {
	qrHash, err := r.generateUniqueCodeQ(ctx, q, "guest", "qr_hash", 32, mixedAlphaNum)
	if err != nil {
		return 0, err
	}
	const ins = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status, purchased_by_user_id, purchase_price, purchase_price_cents)
		VALUES ($1, $2, FALSE, $3, $4, $5, $6, $7, $8)
		RETURNING id`
	var id int64
	if err := q.QueryRow(ctx, ins, name, qrHash, partyID, addedByID, paymentStatus, purchasedByID, float64(priceCents)/100.0, priceCents).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func (r *Repo) CreateFreeGuest(ctx context.Context, partyID, addedByID int64, name string, purchasedByID *int64, paymentStatus string, priceCents int64) (*models.Guest, error) {
	id, err := r.createFreeGuestRow(ctx, r.pool, partyID, addedByID, name, purchasedByID, paymentStatus, priceCents)
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

// CreateFreeGuestWithCapacity reserves a slot under a party row lock before
// inserting, preventing concurrent purchases from exceeding max_guests.
func (r *Repo) CreateFreeGuestWithCapacity(ctx context.Context, partyID, addedByID int64, name string, purchasedByID *int64, paymentStatus string, priceCents int64) (*models.Guest, error) {
	var id int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, partyID, 1); err != nil {
			return err
		}
		var err error
		id, err = r.createFreeGuestRow(ctx, tx, partyID, addedByID, name, purchasedByID, paymentStatus, priceCents)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

type PaymentChargeParams struct {
	Provider         string
	ChargeID         string
	PaymentToken     string
	QRFilename       string
	EMVCode          string
	ExpiresAt        *time.Time
	TicketURL        *string
	IdempotencyKey   *string
	PriceCents       int64
	ServiceFeeCents  int64
	PlatformFeeCents int64
	PixFeeCents      int64
}

func (r *Repo) createPendingOwnerInviteGuestRow(ctx context.Context, q guestQuerier, partyID, addedByID int64, name, provider, paymentToken string, priceCents int64) (int64, error) {
	qrHash, err := r.generateUniqueCodeQ(ctx, q, "guest", "qr_hash", 32, mixedAlphaNum)
	if err != nil {
		return 0, err
	}
	purchaseLink, err := r.generateUniqueCodeQ(ctx, q, "guest", "purchase_link_id", 24, upperAlphaNum)
	if err != nil {
		return 0, err
	}
	const ins = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
			payment_provider, payment_token, purchase_link_id, purchase_price, purchase_price_cents)
		VALUES ($1, $2, FALSE, $3, $4, 'pending_owner_invite', $5, $6, $7, $8, $9)
		RETURNING id`
	var id int64
	if err := q.QueryRow(ctx, ins, name, qrHash, partyID, addedByID, provider, nullIfEmpty(paymentToken), purchaseLink, float64(priceCents)/100.0, priceCents).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func (r *Repo) CreatePendingOwnerInviteGuest(ctx context.Context, partyID, addedByID int64, name, provider, paymentToken string, priceCents int64) (*models.Guest, error) {
	id, err := r.createPendingOwnerInviteGuestRow(ctx, r.pool, partyID, addedByID, name, provider, paymentToken, priceCents)
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

func (r *Repo) CreatePendingOwnerInviteGuestWithCapacity(ctx context.Context, partyID, addedByID int64, name, provider, paymentToken string, priceCents int64) (*models.Guest, error) {
	var id int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, partyID, 1); err != nil {
			return err
		}
		var err error
		id, err = r.createPendingOwnerInviteGuestRow(ctx, tx, partyID, addedByID, name, provider, paymentToken, priceCents)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

// GenerateGuestQRHash allocates a unique guest QR hash. Callers that create a
// payment charge before inserting the guest must use the same hash in both
// places, otherwise the provider's external_reference will not match.
func (r *Repo) GenerateGuestQRHash(ctx context.Context) (string, error) {
	return r.generateUniqueCode(ctx, "guest", "qr_hash", 32, mixedAlphaNum)
}

func (r *Repo) createPaymentGuestRow(ctx context.Context, q guestQuerier, partyID, addedByID int64, name, qrHash, paymentStatus string, p PaymentChargeParams, purchasedByID *int64, withPurchaseLink bool) (int64, error) {
	if qrHash == "" {
		var err error
		qrHash, err = r.generateUniqueCodeQ(ctx, q, "guest", "qr_hash", 32, mixedAlphaNum)
		if err != nil {
			return 0, err
		}
	}
	var purchaseLink *string
	if withPurchaseLink {
		pl, err := r.generateUniqueCodeQ(ctx, q, "guest", "purchase_link_id", 24, upperAlphaNum)
		if err != nil {
			return 0, err
		}
		purchaseLink = &pl
	}
	const ins = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
			payment_provider, payment_charge_id, payment_token, pix_qr_code_filename, pix_emv_code,
			pix_created_at, pix_expires_at, payment_ticket_url, payment_idempotency_key,
			purchase_link_id, purchased_by_user_id, purchase_price, purchase_price_cents,
			service_fee_cents, platform_fee_cents, pix_fee_cents)
		VALUES ($1, $2, FALSE, $3, $4, $5, $6, $7, $8, $9, $10, NOW(), $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
		RETURNING id`
	var id int64
	if err := q.QueryRow(ctx, ins,
		name, qrHash, partyID, addedByID, paymentStatus,
		p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken), p.QRFilename, p.EMVCode,
		p.ExpiresAt, p.TicketURL, p.IdempotencyKey,
		purchaseLink, purchasedByID, float64(p.PriceCents)/100.0, p.PriceCents,
		p.ServiceFeeCents, p.PlatformFeeCents, p.PixFeeCents,
	).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func (r *Repo) CreatePaymentGuest(ctx context.Context, partyID, addedByID int64, name, qrHash, paymentStatus string, p PaymentChargeParams, purchasedByID *int64, withPurchaseLink bool) (*models.Guest, error) {
	id, err := r.createPaymentGuestRow(ctx, r.pool, partyID, addedByID, name, qrHash, paymentStatus, p, purchasedByID, withPurchaseLink)
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

func (r *Repo) CreatePaymentGuestWithCapacity(ctx context.Context, partyID, addedByID int64, name, qrHash, paymentStatus string, p PaymentChargeParams, purchasedByID *int64, withPurchaseLink bool) (*models.Guest, error) {
	var id int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, partyID, 1); err != nil {
			return err
		}
		var err error
		id, err = r.createPaymentGuestRow(ctx, tx, partyID, addedByID, name, qrHash, paymentStatus, p, purchasedByID, withPurchaseLink)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

// CreateReservedGuestWithCapacity inserts a pending guest without a charge so
// the capacity slot is reserved before the external Pix call. If the provider
// fails, callers mark the guest as failed to release the slot.
func (r *Repo) CreateReservedGuestWithCapacity(ctx context.Context, partyID, addedByID int64, name, qrHash, provider string, purchasedByID *int64, priceCents int64) (*models.Guest, error) {
	var id int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, partyID, 1); err != nil {
			return err
		}
		const ins = `
			INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
				payment_provider, purchased_by_user_id, purchase_price, purchase_price_cents)
			VALUES ($1, $2, FALSE, $3, $4, 'pending', $5, $6, $7, $8)
			RETURNING id`
		return tx.QueryRow(ctx, ins, name, qrHash, partyID, addedByID, provider, purchasedByID, float64(priceCents)/100.0, priceCents).Scan(&id)
	})
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

func (r *Repo) GetGuestByID(ctx context.Context, id int64) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.id = $1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, id))
}

func (r *Repo) GetGuestByQRHash(ctx context.Context, qrHash string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.qr_hash = $1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, qrHash))
}

func (r *Repo) GetGuestByQRHashAndParty(ctx context.Context, partyID int64, qrHash string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.party_id = $1 AND g.qr_hash = $2`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, partyID, qrHash))
}

func (r *Repo) GetGuestByChargeID(ctx context.Context, chargeID string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.payment_charge_id = $1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, chargeID))
}

func (r *Repo) GetGuestByChargeIDAndProvider(ctx context.Context, chargeID, provider string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.payment_charge_id = $1 AND g.payment_provider = $2`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, chargeID, provider))
}

// GetGuestByPaymentToken looks up a guest by CSPRNG payment_token, with fallback restricted to legacy AbacatePay.
func (r *Repo) GetGuestByPaymentToken(ctx context.Context, token string) (*models.Guest, error) {
	if token == "" {
		return nil, ErrNotFound
	}
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.payment_token = $1
		   OR (g.payment_charge_id = $1 AND g.payment_provider = 'abacatepay')
		LIMIT 1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, token))
}

func (r *Repo) GetGuestByPurchaseLinkID(ctx context.Context, linkID string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.purchase_link_id = $1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, linkID))
}

func (r *Repo) FindUserTicketForParty(ctx context.Context, partyID, userID int64, status string) (*models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.party_id = $1 AND g.purchased_by_user_id = $2 AND g.payment_status = $3
		ORDER BY g.id DESC LIMIT 1`, guestSelectCols)
	return scanGuest(r.pool.QueryRow(ctx, q, partyID, userID, status))
}

type GuestPage struct {
	Guests     []models.Guest
	TotalItems int64
}

func (r *Repo) ListGuestsPaginated(ctx context.Context, partyID int64, page, perPage int, search, sortBy, sortDir string) (GuestPage, error) {
	sortMap := map[string]string{
		"name":           "g.name",
		"entered":        "g.entered",
		"check_in_time":  "g.check_in_time",
		"added_by":       "COALESCE(NULLIF(TRIM(COALESCE(au.first_name, '') || ' ' || COALESCE(au.last_name, '')), ''), au.username)",
		"purchased_by":   "COALESCE(NULLIF(TRIM(COALESCE(pu.first_name, '') || ' ' || COALESCE(pu.last_name, '')), ''), pu.username, '')",
		"payment_status": "g.payment_status",
	}
	col, ok := sortMap[sortBy]
	if !ok {
		col = "g.name"
	}
	dir := "ASC"
	if strings.EqualFold(sortDir, "desc") {
		dir = "DESC"
	}

	var args []any
	args = append(args, partyID)
	where := "g.party_id = $1"
	if s := strings.TrimSpace(search); s != "" {
		args = append(args, "%"+s+"%")
		where += fmt.Sprintf(" AND g.name ILIKE $%d", len(args))
	}

	countQ := fmt.Sprintf(`SELECT COUNT(*) FROM guest g WHERE %s`, where)
	var total int64
	if err := r.pool.QueryRow(ctx, countQ, args...).Scan(&total); err != nil {
		return GuestPage{}, err
	}

	offset := (page - 1) * perPage
	args = append(args, perPage, offset)
	listQ := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE %s
		ORDER BY %s %s NULLS LAST
		LIMIT $%d OFFSET $%d`, guestSelectCols, where, col, dir, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		return GuestPage{}, err
	}
	defer rows.Close()

	var guests []models.Guest
	for rows.Next() {
		g, err := scanGuest(rows)
		if err != nil {
			return GuestPage{}, err
		}
		guests = append(guests, *g)
	}
	return GuestPage{Guests: guests, TotalItems: total}, rows.Err()
}

func (r *Repo) ListAllGuestsForExport(ctx context.Context, partyID int64) ([]models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.party_id = $1
		ORDER BY g.id ASC`, guestSelectCols)
	rows, err := r.pool.Query(ctx, q, partyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.Guest
	for rows.Next() {
		g, err := scanGuest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

func (r *Repo) ListCheckInTimestamps(ctx context.Context, partyID int64) ([]time.Time, error) {
	const q = `SELECT check_in_time FROM guest WHERE party_id = $1 AND entered = TRUE AND check_in_time IS NOT NULL`
	rows, err := r.pool.Query(ctx, q, partyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var ts time.Time
		if err := rows.Scan(&ts); err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

type CheckInOutcome struct {
	Guest      *models.Guest
	IsNewEntry bool
	Unpaid     bool
}

// AtomicCheckIn performs an atomic conditional update to prevent concurrent double check-in.
func (r *Repo) AtomicCheckIn(ctx context.Context, partyID int64, qrHash string, ticketPriceCents int64) (CheckInOutcome, error) {
	const updateQ = `
		UPDATE guest
		SET entered = TRUE, check_in_time = NOW()
		WHERE party_id = $1 AND qr_hash = $2 AND entered = FALSE
			AND (payment_status IN ('paid', 'not_applicable') OR ($3 <= 0 AND COALESCE(purchase_price_cents, 0) <= 0))
		RETURNING id`

	var updatedID int64
	err := r.pool.QueryRow(ctx, updateQ, partyID, qrHash, ticketPriceCents).Scan(&updatedID)
	if err == nil {
		g, getErr := r.GetGuestByID(ctx, updatedID)
		if getErr != nil {
			return CheckInOutcome{}, getErr
		}
		return CheckInOutcome{Guest: g, IsNewEntry: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CheckInOutcome{}, err
	}

	// Either not found, unpaid, or already entered
	g, err := r.GetGuestByQRHashAndParty(ctx, partyID, qrHash)
	if err != nil {
		return CheckInOutcome{}, err
	}
	paidRequired := ticketPriceCents > 0 || (g.PurchasePriceCents != nil && *g.PurchasePriceCents > 0)
	if paidRequired && g.PaymentStatus != "paid" && g.PaymentStatus != "not_applicable" {
		return CheckInOutcome{Guest: g, Unpaid: true}, nil
	}
	return CheckInOutcome{Guest: g, IsNewEntry: false}, nil
}

func (r *Repo) ToggleEntryManually(ctx context.Context, partyID int64, qrHash string) (*models.Guest, error) {
	const q = `
		UPDATE guest
		SET entered = NOT entered,
			check_in_time = CASE WHEN NOT entered THEN NOW() ELSE NULL END
		WHERE party_id = $1 AND qr_hash = $2
		RETURNING id`
	var id int64
	err := r.pool.QueryRow(ctx, q, partyID, qrHash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

func (r *Repo) UpdateGuestName(ctx context.Context, partyID int64, qrHash, newName string) (*models.Guest, error) {
	const q = `UPDATE guest SET name = $1 WHERE party_id = $2 AND qr_hash = $3 RETURNING id`
	var id int64
	err := r.pool.QueryRow(ctx, q, newName, partyID, qrHash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

func (r *Repo) DeleteGuest(ctx context.Context, partyID int64, qrHash string) (*models.Guest, error) {
	g, err := r.GetGuestByQRHashAndParty(ctx, partyID, qrHash)
	if err != nil {
		return nil, err
	}
	const q = `DELETE FROM guest WHERE id = $1`
	if _, err := r.pool.Exec(ctx, q, g.ID); err != nil {
		return nil, err
	}
	return g, nil
}

func (r *Repo) UpdateGuestPaymentCharge(ctx context.Context, guestID int64, name, status string, p PaymentChargeParams) error {
	const q = `
		UPDATE guest
		SET name = $1, payment_status = $2, payment_provider = $3, payment_charge_id = $4,
			payment_token = COALESCE(payment_token, $5),
			pix_qr_code_filename = $6, pix_emv_code = $7, pix_created_at = NOW(),
			pix_expires_at = $8, payment_ticket_url = $9, payment_idempotency_key = $10,
			purchase_price = $11, purchase_price_cents = $12,
			service_fee_cents = $13, platform_fee_cents = $14, pix_fee_cents = $15
		WHERE id = $16`
	_, err := r.pool.Exec(ctx, q,
		name, status, p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken),
		p.QRFilename, p.EMVCode, p.ExpiresAt, p.TicketURL, p.IdempotencyKey,
		float64(p.PriceCents)/100.0, p.PriceCents,
		p.ServiceFeeCents, p.PlatformFeeCents, p.PixFeeCents, guestID,
	)
	return err
}

// UpdateGuestPaymentChargeWithCapacity atomically verifies party capacity if the
// guest row does not currently occupy a capacity slot (e.g. failed or expired Pix).
func (r *Repo) UpdateGuestPaymentChargeWithCapacity(ctx context.Context, partyID, guestID int64, name, status string, p PaymentChargeParams) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var curStatus string
		var curExpires *time.Time
		err := tx.QueryRow(ctx, `
			SELECT payment_status, pix_expires_at
			FROM guest
			WHERE id = $1 AND party_id = $2
			FOR UPDATE`, guestID, partyID).Scan(&curStatus, &curExpires)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		isExpiredPending := (curStatus == "pending" || curStatus == "pending_owner_invite") &&
			curExpires != nil && !time.Now().UTC().Before(*curExpires)
		occupiesSlot := curStatus != "failed" && curStatus != "refunded" && !isExpiredPending
		if !occupiesSlot {
			if err := r.checkCapacityTx(ctx, tx, partyID, 1); err != nil {
				return err
			}
		}

		const q = `
			UPDATE guest
			SET name = $1, payment_status = $2, payment_provider = $3, payment_charge_id = $4,
				payment_token = COALESCE(payment_token, $5),
				pix_qr_code_filename = $6, pix_emv_code = $7, pix_created_at = NOW(),
				pix_expires_at = $8, payment_ticket_url = $9, payment_idempotency_key = $10,
				purchase_price = $11, purchase_price_cents = $12,
				service_fee_cents = $13, platform_fee_cents = $14, pix_fee_cents = $15
			WHERE id = $16 AND party_id = $17`
		_, err = tx.Exec(ctx, q,
			name, status, p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken),
			p.QRFilename, p.EMVCode, p.ExpiresAt, p.TicketURL, p.IdempotencyKey,
			float64(p.PriceCents)/100.0, p.PriceCents,
			p.ServiceFeeCents, p.PlatformFeeCents, p.PixFeeCents, guestID, partyID,
		)
		return err
	})
}

func (r *Repo) MarkGuestPaid(ctx context.Context, guestID int64, fallbackPriceCents int64) (bool, error) {
	const q = `
		UPDATE guest
		SET payment_status = 'paid',
			purchase_price = COALESCE(purchase_price, $1),
			purchase_price_cents = COALESCE(purchase_price_cents, $2)
		WHERE id = $3 AND payment_status NOT IN ('paid', 'refunded')
		RETURNING id`
	var id int64
	err := r.pool.QueryRow(ctx, q, float64(fallbackPriceCents)/100.0, fallbackPriceCents, guestID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *Repo) MarkGuestPaymentFailed(ctx context.Context, guestID int64) error {
	const q = `UPDATE guest SET payment_status = 'failed' WHERE id = $1 AND payment_status IN ('pending', 'pending_owner_invite')`
	_, err := r.pool.Exec(ctx, q, guestID)
	return err
}

func (r *Repo) MarkGuestRefunded(ctx context.Context, guestID int64) error {
	const q = `UPDATE guest SET payment_status = 'refunded' WHERE id = $1 AND payment_status <> 'refunded'`
	_, err := r.pool.Exec(ctx, q, guestID)
	return err
}

func (r *Repo) SetGuestPurchasedBy(ctx context.Context, guestID, userID int64) error {
	const q = `UPDATE guest SET purchased_by_user_id = $1 WHERE id = $2 AND purchased_by_user_id IS NULL`
	_, err := r.pool.Exec(ctx, q, userID, guestID)
	return err
}

type UserTicket struct {
	Guest            models.Guest
	PartyName        string
	OrderID          *int64
	OrderPublicToken *string
}

func (r *Repo) ListUserPurchasedTickets(ctx context.Context, userID int64) ([]UserTicket, error) {
	const q = `
		SELECT g.id, g.name, g.qr_hash, g.entered, g.check_in_time, g.party_id, g.added_by_user_id,
			g.payment_status, g.payment_provider, g.payment_charge_id, g.payment_token,
			g.pix_qr_code_filename, g.pix_emv_code, g.pix_created_at, g.pix_expires_at,
			g.payment_ticket_url, g.payment_idempotency_key,
			g.purchase_link_id, g.purchased_by_user_id,
			COALESCE(g.purchase_price_cents, CASE WHEN g.purchase_price IS NOT NULL THEN ROUND(g.purchase_price * 100)::BIGINT END),
			g.ticket_tier_id, g.ticket_tier_name,
			p.name, g.order_id, o.public_token
		FROM guest g
		JOIN party p ON p.id = g.party_id
		LEFT JOIN ticket_order o ON o.id = g.order_id
		WHERE g.purchased_by_user_id = $1
		ORDER BY g.id DESC`
	rows, err := r.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserTicket
	for rows.Next() {
		var t UserTicket
		if err := rows.Scan(
			&t.Guest.ID, &t.Guest.Name, &t.Guest.QRHash, &t.Guest.Entered, &t.Guest.CheckInTime,
			&t.Guest.PartyID, &t.Guest.AddedByUserID, &t.Guest.PaymentStatus, &t.Guest.PaymentProvider,
			&t.Guest.PaymentChargeID, &t.Guest.PaymentToken,
			&t.Guest.PixQRCodeFilename, &t.Guest.PixEMVCode, &t.Guest.PixCreatedAt, &t.Guest.PixExpiresAt,
			&t.Guest.PaymentTicketURL, &t.Guest.PaymentIdempotencyKey,
			&t.Guest.PurchaseLinkID, &t.Guest.PurchasedByUserID, &t.Guest.PurchasePriceCents,
			&t.Guest.TicketTierID, &t.Guest.TicketTierName,
			&t.PartyName, &t.OrderID, &t.OrderPublicToken,
		); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// --- Ticket orders (multi-ticket purchases) ---

const ticketOrderCols = `id, party_id, buyer_user_id, buyer_name, buyer_email, buyer_tax_id, buyer_cellphone,
	public_token, manage_token, quantity, unit_price_cents, subtotal_cents, discount_cents, total_price_cents,
	coupon_id, coupon_code_snapshot, promoter_name_snapshot,
	payment_status, payment_provider, payment_charge_id, payment_token, pix_qr_code_filename, pix_emv_code,
	pix_created_at, pix_expires_at, payment_ticket_url, payment_idempotency_key, created_at, paid_at, email_sent_at,
	service_fee_cents, platform_fee_cents, pix_fee_cents`

func scanTicketOrder(row pgx.Row) (*models.TicketOrder, error) {
	var o models.TicketOrder
	err := row.Scan(
		&o.ID, &o.PartyID, &o.BuyerUserID, &o.BuyerName, &o.BuyerEmail, &o.BuyerTaxID, &o.BuyerCellphone,
		&o.PublicToken, &o.ManageToken, &o.Quantity, &o.UnitPriceCents, &o.SubtotalCents, &o.DiscountCents, &o.TotalPriceCents,
		&o.CouponID, &o.CouponCodeSnapshot, &o.PromoterNameSnapshot,
		&o.PaymentStatus, &o.PaymentProvider, &o.PaymentChargeID, &o.PaymentToken, &o.PixQRCodeFilename, &o.PixEMVCode,
		&o.PixCreatedAt, &o.PixExpiresAt, &o.PaymentTicketURL, &o.PaymentIdempotencyKey, &o.CreatedAt, &o.PaidAt, &o.EmailSentAt,
		&o.ServiceFeeCents, &o.PlatformFeeCents, &o.PixFeeCents,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *Repo) GetTicketOrderByID(ctx context.Context, id int64) (*models.TicketOrder, error) {
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order WHERE id = $1`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, id))
}

func (r *Repo) GetTicketOrderByPaymentToken(ctx context.Context, token string) (*models.TicketOrder, error) {
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order WHERE payment_token = $1`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, token))
}

func (r *Repo) GetTicketOrderByPublicToken(ctx context.Context, token string) (*models.TicketOrder, error) {
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order WHERE public_token = $1`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, token))
}

func (r *Repo) GetTicketOrderByChargeIDAndProvider(ctx context.Context, chargeID, provider string) (*models.TicketOrder, error) {
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order WHERE payment_charge_id = $1 AND payment_provider = $2`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, chargeID, provider))
}

func (r *Repo) GetPendingTicketOrder(ctx context.Context, partyID, buyerUserID int64) (*models.TicketOrder, error) {
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order
		WHERE party_id = $1 AND buyer_user_id = $2 AND payment_status = 'pending'
		ORDER BY id DESC LIMIT 1`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, partyID, buyerUserID))
}

// CreateTicketOrder reserves one slot per guest and persists the order and its
// guests atomically. QR hashes are generated before the transaction so no pool
// query runs while the party row is locked.
func (r *Repo) CreateTicketOrder(ctx context.Context, partyID, buyerUserID int64, names []string, unitPriceCents int64, provider string, markPaid bool) (*models.TicketOrder, error) {
	if len(names) == 0 {
		return nil, errors.New("ticket order requires at least one guest")
	}
	qrHashes := make([]string, len(names))
	for i := range names {
		h, err := r.GenerateGuestQRHash(ctx)
		if err != nil {
			return nil, err
		}
		qrHashes[i] = h
	}
	publicToken := randomURLSafe(24)
	total := unitPriceCents * int64(len(names))
	status := "pending"
	guestStatus := "pending"
	var paidAt *time.Time
	if markPaid {
		status = "paid"
		guestStatus = "not_applicable"
		now := time.Now()
		paidAt = &now
	}

	var orderID int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, partyID, len(names)); err != nil {
			return err
		}
		const insOrder = `
			INSERT INTO ticket_order (party_id, buyer_user_id, public_token, quantity, unit_price_cents,
				subtotal_cents, discount_cents, total_price_cents, payment_status, payment_provider, paid_at)
			VALUES ($1, $2, $3, $4, $5, $6, 0, $6, $7, $8, $9)
			RETURNING id`
		if err := tx.QueryRow(ctx, insOrder, partyID, buyerUserID, publicToken, len(names), unitPriceCents, total, status, provider, paidAt).Scan(&orderID); err != nil {
			return err
		}
		const insGuest = `
			INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
				payment_provider, purchased_by_user_id, order_id, purchase_price, purchase_price_cents)
			VALUES ($1, $2, FALSE, $3, $4, $5, $6, $4, $7, $8, $9)`
		for i, name := range names {
			if _, err := tx.Exec(ctx, insGuest, name, qrHashes[i], partyID, buyerUserID, guestStatus, provider, orderID, float64(unitPriceCents)/100.0, unitPriceCents); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return r.GetTicketOrderByID(ctx, orderID)
}

func (r *Repo) UpdateTicketOrderCharge(ctx context.Context, orderID int64, p PaymentChargeParams) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		const q = `
			UPDATE ticket_order
			SET payment_provider = $1, payment_charge_id = $2, payment_token = $3,
				pix_qr_code_filename = $4, pix_emv_code = $5, pix_created_at = NOW(),
				pix_expires_at = $6, payment_ticket_url = $7, payment_idempotency_key = $8,
				service_fee_cents = $9, platform_fee_cents = $10, pix_fee_cents = $11
			WHERE id = $12 AND payment_status = 'pending'`
		if _, err := tx.Exec(ctx, q, p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken), p.QRFilename, p.EMVCode, p.ExpiresAt, p.TicketURL, p.IdempotencyKey, p.ServiceFeeCents, p.PlatformFeeCents, p.PixFeeCents, orderID); err != nil {
			return err
		}
		// Mirror the expiry on the guests so the capacity query can release
		// slots from abandoned Pix orders even before they are swept.
		_, err := tx.Exec(ctx, `
			UPDATE guest SET pix_created_at = NOW(), pix_expires_at = $1
			WHERE order_id = $2 AND payment_status = 'pending'`, p.ExpiresAt, orderID)
		return err
	})
}

func (r *Repo) ListGuestsByOrderID(ctx context.Context, orderID int64) ([]models.Guest, error) {
	q := fmt.Sprintf(`
		SELECT %s FROM guest g
		LEFT JOIN "user" au ON au.id = g.added_by_user_id
		LEFT JOIN "user" pu ON pu.id = g.purchased_by_user_id
		WHERE g.order_id = $1
		ORDER BY g.id`, guestSelectCols)
	rows, err := r.pool.Query(ctx, q, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Guest
	for rows.Next() {
		g, err := scanGuest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	return out, rows.Err()
}

// MarkTicketOrderPaid is idempotent: repeated webhooks only move guests once.
func (r *Repo) MarkTicketOrderPaid(ctx context.Context, orderID int64) (bool, error) {
	changed := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var unitPrice int64
		err := tx.QueryRow(ctx, `
			UPDATE ticket_order SET payment_status = 'paid', paid_at = NOW()
			WHERE id = $1 AND payment_status NOT IN ('paid', 'refunded')
			RETURNING unit_price_cents`, orderID).Scan(&unitPrice)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		changed = true
		_, err = tx.Exec(ctx, `
			UPDATE guest SET payment_status = 'paid', purchase_price_cents = COALESCE(purchase_price_cents, $2)
			WHERE order_id = $1 AND payment_status <> 'refunded'`, orderID, unitPrice)
		return err
	})
	return changed, err
}

func (r *Repo) UpdateOrderGuestName(ctx context.Context, orderID int64, qrHash, newName string) error {
	tag, err := r.pool.Exec(ctx, `UPDATE guest SET name = $1 WHERE order_id = $2 AND qr_hash = $3`, newName, orderID, qrHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repo) MarkTicketOrderRefunded(ctx context.Context, orderID int64) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ticket_order SET payment_status = 'refunded' WHERE id = $1`, orderID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE guest SET payment_status = 'refunded' WHERE order_id = $1`, orderID)
		return err
	})
}

func (r *Repo) MarkTicketOrderExpired(ctx context.Context, orderID int64) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ticket_order SET payment_status = 'expired' WHERE id = $1 AND payment_status = 'pending'`, orderID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE guest SET payment_status = 'failed' WHERE order_id = $1 AND payment_status IN ('pending', 'pending_owner_invite')`, orderID)
		return err
	})
}

func (r *Repo) MarkTicketOrderFailed(ctx context.Context, orderID int64) error {
	return r.MarkTicketOrderExpired(ctx, orderID)
}

// ExpireStaleTicketOrders releases capacity held by abandoned Pix orders.
func (r *Repo) ExpireStaleTicketOrders(ctx context.Context, partyID, buyerUserID int64) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE ticket_order SET payment_status = 'expired'
			WHERE party_id = $1 AND buyer_user_id = $2 AND payment_status = 'pending'
			  AND pix_expires_at IS NOT NULL AND pix_expires_at <= NOW()
			RETURNING id`, partyID, buyerUserID)
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.Exec(ctx, `UPDATE guest SET payment_status = 'failed' WHERE order_id = $1 AND payment_status IN ('pending', 'pending_owner_invite')`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- Mercado Pago OAuth Accounts ---

const mpAccountCols = `id, user_id, mp_user_id, mp_email, mp_nickname, public_key,
	access_token_encrypted, refresh_token_encrypted, scope, live_mode,
	token_expires_at, is_active, connected_at, updated_at`

func scanMPAccount(row pgx.Row) (*models.MercadoPagoAccount, error) {
	var a models.MercadoPagoAccount
	err := row.Scan(
		&a.ID, &a.UserID, &a.MPUserID, &a.MPEmail, &a.MPNickname, &a.PublicKey,
		&a.AccessTokenEncrypted, &a.RefreshTokenEncrypted, &a.Scope, &a.LiveMode,
		&a.TokenExpiresAt, &a.IsActive, &a.ConnectedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *Repo) GetMercadoPagoAccountByUserID(ctx context.Context, userID int64) (*models.MercadoPagoAccount, error) {
	q := fmt.Sprintf(`SELECT %s FROM mercado_pago_account WHERE user_id = $1`, mpAccountCols)
	return scanMPAccount(r.pool.QueryRow(ctx, q, userID))
}

func (r *Repo) GetMercadoPagoAccountByID(ctx context.Context, accountID int64) (*models.MercadoPagoAccount, error) {
	q := fmt.Sprintf(`SELECT %s FROM mercado_pago_account WHERE id = $1`, mpAccountCols)
	return scanMPAccount(r.pool.QueryRow(ctx, q, accountID))
}

func (r *Repo) DeactivateMercadoPagoAccountByID(ctx context.Context, accountID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE mercado_pago_account SET is_active = FALSE, updated_at = NOW() WHERE id = $1`, accountID)
	return err
}

func (r *Repo) UpdateMercadoPagoTokens(ctx context.Context, accountID int64, accessEnc, refreshEnc string, expiresAt time.Time, scope *string, liveMode *bool) error {
	const upd = `
		UPDATE mercado_pago_account
		SET access_token_encrypted = $1,
			refresh_token_encrypted = $2,
			token_expires_at = $3,
			scope = COALESCE($4, scope),
			live_mode = COALESCE($5, live_mode),
			is_active = TRUE,
			updated_at = NOW()
		WHERE id = $6`
	_, err := r.pool.Exec(ctx, upd, accessEnc, refreshEnc, expiresAt, scope, liveMode, accountID)
	return err
}

func (r *Repo) GetMercadoPagoAccountByMPUserID(ctx context.Context, mpUserID string) (*models.MercadoPagoAccount, error) {
	q := fmt.Sprintf(`SELECT %s FROM mercado_pago_account WHERE mp_user_id = $1`, mpAccountCols)
	return scanMPAccount(r.pool.QueryRow(ctx, q, mpUserID))
}

func (r *Repo) UpsertMercadoPagoAccount(ctx context.Context, a models.MercadoPagoAccount) (*models.MercadoPagoAccount, error) {
	const q = `
		INSERT INTO mercado_pago_account (
			user_id, mp_user_id, mp_email, mp_nickname, public_key,
			access_token_encrypted, refresh_token_encrypted, scope, live_mode,
			token_expires_at, is_active, connected_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NOW(), NOW())
		ON CONFLICT (user_id) DO UPDATE SET
			mp_user_id = EXCLUDED.mp_user_id,
			mp_email = COALESCE(EXCLUDED.mp_email, mercado_pago_account.mp_email),
			mp_nickname = COALESCE(EXCLUDED.mp_nickname, mercado_pago_account.mp_nickname),
			public_key = COALESCE(EXCLUDED.public_key, mercado_pago_account.public_key),
			access_token_encrypted = EXCLUDED.access_token_encrypted,
			refresh_token_encrypted = EXCLUDED.refresh_token_encrypted,
			scope = COALESCE(EXCLUDED.scope, mercado_pago_account.scope),
			live_mode = EXCLUDED.live_mode,
			token_expires_at = EXCLUDED.token_expires_at,
			is_active = TRUE,
			updated_at = NOW()`
	if _, err := r.pool.Exec(ctx, q,
		a.UserID, a.MPUserID, a.MPEmail, a.MPNickname, a.PublicKey,
		a.AccessTokenEncrypted, a.RefreshTokenEncrypted, a.Scope, a.LiveMode,
		a.TokenExpiresAt, a.IsActive,
	); err != nil {
		return nil, err
	}
	return r.GetMercadoPagoAccountByUserID(ctx, a.UserID)
}

func (r *Repo) DeleteMercadoPagoAccountByUserID(ctx context.Context, userID int64) (bool, error) {
	tag, err := r.pool.Exec(ctx, `DELETE FROM mercado_pago_account WHERE user_id = $1`, userID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *Repo) DeactivateMercadoPagoAccountByMPUserID(ctx context.Context, mpUserID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE mercado_pago_account SET is_active = FALSE, updated_at = NOW() WHERE mp_user_id = $1`, mpUserID)
	return err
}

// RefreshMercadoPagoAccountWithLock locks the row with FOR UPDATE and lets refreshFn rotate tokens atomically.
func (r *Repo) RefreshMercadoPagoAccountWithLock(
	ctx context.Context,
	accountID int64,
	refreshFn func(locked *models.MercadoPagoAccount) (newAccessEnc, newRefreshEnc string, newExpiresAt time.Time, newScope *string, newLiveMode *bool, revoke bool, err error),
) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := fmt.Sprintf(`SELECT %s FROM mercado_pago_account WHERE id = $1 FOR UPDATE`, mpAccountCols)
	acc, err := scanMPAccount(tx.QueryRow(ctx, q, accountID))
	if err != nil {
		return err
	}
	if !acc.IsActive {
		return ErrNotFound
	}

	newAccessEnc, newRefreshEnc, newExpiresAt, newScope, newLiveMode, revoke, fnErr := refreshFn(acc)
	if revoke {
		_, _ = tx.Exec(ctx, `UPDATE mercado_pago_account SET is_active = FALSE, updated_at = NOW() WHERE id = $1`, acc.ID)
		_ = tx.Commit(ctx)
		return fnErr
	}
	if fnErr != nil {
		return fnErr
	}
	if newAccessEnc == "" {
		return nil
	}

	const upd = `
		UPDATE mercado_pago_account
		SET access_token_encrypted = $1,
			refresh_token_encrypted = $2,
			token_expires_at = $3,
			scope = COALESCE($4, scope),
			live_mode = COALESCE($5, live_mode),
			is_active = TRUE,
			updated_at = NOW()
		WHERE id = $6`
	if _, err := tx.Exec(ctx, upd, newAccessEnc, newRefreshEnc, newExpiresAt, newScope, newLiveMode, acc.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// --- Code generators ---

const (
	upperAlphaNum = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	mixedAlphaNum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

func (r *Repo) generateUniqueCode(ctx context.Context, table, column string, length int, alphabet string) (string, error) {
	return r.generateUniqueCodeQ(ctx, r.pool, table, column, length, alphabet)
}

// generateUniqueCodeQ runs the uniqueness probe on the provided querier. Inside
// a transaction this must be the transaction itself; using the pool there can
// deadlock when every pool connection is held by transactions waiting on the
// same row lock.
func (r *Repo) generateUniqueCodeQ(ctx context.Context, q guestQuerier, table, column string, length int, alphabet string) (string, error) {
	for i := 0; i < 20; i++ {
		code := randomFromAlphabet(length, alphabet)
		query := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE %s = $1)`, table, column)
		var exists bool
		if err := q.QueryRow(ctx, query, code).Scan(&exists); err != nil {
			return "", err
		}
		if !exists {
			return code, nil
		}
	}
	return "", errors.New("failed to generate unique code")
}

// --- Refresh sessions ---

func (r *Repo) CreateRefreshSession(ctx context.Context, userID int64, tokenID string, expiresAt time.Time) error {
	const q = `INSERT INTO refresh_session (user_id, token_id, expires_at) VALUES ($1, $2, $3)`
	_, err := r.pool.Exec(ctx, q, userID, tokenID, expiresAt)
	return err
}

// ConsumeRefreshSession atomically revokes a refresh token id. It returns false
// when the token was already used, revoked or expired (reuse detection).
func (r *Repo) ConsumeRefreshSession(ctx context.Context, userID int64, tokenID string) (bool, error) {
	const q = `UPDATE refresh_session
	           SET revoked_at = NOW()
	           WHERE user_id = $1 AND token_id = $2 AND revoked_at IS NULL AND expires_at > NOW()`
	tag, err := r.pool.Exec(ctx, q, userID, tokenID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *Repo) RevokeRefreshSession(ctx context.Context, userID int64, tokenID string) error {
	const q = `UPDATE refresh_session SET revoked_at = NOW()
	           WHERE user_id = $1 AND token_id = $2 AND revoked_at IS NULL`
	_, err := r.pool.Exec(ctx, q, userID, tokenID)
	return err
}

// IsRefreshSessionActive reports whether the session bound to an access token
// is still valid. It lets the auth middleware reject access tokens immediately
// after logout or refresh rotation instead of waiting for their TTL to expire.
func (r *Repo) IsRefreshSessionActive(ctx context.Context, userID int64, tokenID string) (bool, error) {
	const q = `SELECT EXISTS(
		SELECT 1 FROM refresh_session
		WHERE user_id = $1 AND token_id = $2 AND revoked_at IS NULL AND expires_at > NOW()
	)`
	var active bool
	if err := r.pool.QueryRow(ctx, q, userID, tokenID).Scan(&active); err != nil {
		return false, err
	}
	return active, nil
}

func (r *Repo) RevokeAllUserSessions(ctx context.Context, userID int64) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE refresh_session SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE "user" SET token_version = token_version + 1 WHERE id = $1`, userID)
		return err
	})
}

func randomFromAlphabet(length int, alphabet string) string {
	b := make([]byte, length)
	max := big.NewInt(int64(len(alphabet)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			b[i] = alphabet[0]
			continue
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b)
}

func randomURLSafe(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
