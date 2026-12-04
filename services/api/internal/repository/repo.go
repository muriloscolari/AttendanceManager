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
	ErrNotFound = errors.New("not found")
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

func (r *Repo) GetUserByID(ctx context.Context, id int64) (*models.User, error) {
	const q = `SELECT id, username, password_hash, email, tax_id, cellphone FROM "user" WHERE id = $1`
	var u models.User
	err := r.pool.QueryRow(ctx, q, id).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Email, &u.TaxID, &u.Cellphone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *Repo) GetUserByEmail(ctx context.Context, email string) (*models.User, error) {
	const q = `SELECT id, username, password_hash, email, tax_id, cellphone FROM "user" WHERE email = $1`
	var u models.User
	err := r.pool.QueryRow(ctx, q, email).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Email, &u.TaxID, &u.Cellphone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *Repo) GetUserByUsername(ctx context.Context, username string) (*models.User, error) {
	const q = `SELECT id, username, password_hash, email, tax_id, cellphone FROM "user" WHERE username = $1`
	var u models.User
	err := r.pool.QueryRow(ctx, q, username).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Email, &u.TaxID, &u.Cellphone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *Repo) CreateUser(ctx context.Context, username, email, passwordHash string) (*models.User, error) {
	const q = `INSERT INTO "user" (username, email, password_hash) VALUES ($1, $2, $3) RETURNING id`
	var id int64
	if err := r.pool.QueryRow(ctx, q, username, email, passwordHash).Scan(&id); err != nil {
		return nil, err
	}
	return &models.User{ID: id, Username: username, Email: email, PasswordHash: passwordHash}, nil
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

// --- Parties ---

const partySelectCols = `id, name, party_code, created_at, user_id, logo_filename, shareable_link_id,
	public_description, show_guest_count, share_code, COALESCE(ticket_price_cents, ROUND(ticket_price * 100)::BIGINT),
	allow_public_purchase, location, event_date, event_time::text, invite_font`

func scanParty(row pgx.Row) (*models.Party, error) {
	var p models.Party
	err := row.Scan(
		&p.ID, &p.Name, &p.PartyCode, &p.CreatedAt, &p.UserID, &p.LogoFilename,
		&p.ShareableLinkID, &p.PublicDescription, &p.ShowGuestCount, &p.ShareCode,
		&p.TicketPriceCents, &p.AllowPublicPurchase, &p.Location, &p.EventDate,
		&p.EventTime, &p.InviteFont,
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
			p.allow_public_purchase, p.location, p.event_date, p.event_time::text, p.invite_font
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
			&p.EventTime, &p.InviteFont,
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
) error {
	const q = `
		UPDATE party
		SET name = $1, public_description = $2, location = $3,
			ticket_price = $4, ticket_price_cents = $5,
			allow_public_purchase = $6, event_date = $7, event_time = $8::time
		WHERE id = $9`
	_, err := r.pool.Exec(ctx, q, name, publicDesc, location, float64(ticketPriceCents)/100.0, ticketPriceCents, allowPublic, eventDate, eventTime, partyID)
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

func (r *Repo) GetPartyStats(ctx context.Context, partyID int64) (models.PartyStats, error) {
	const q = `
		SELECT
			COUNT(*) AS total_invited,
			COUNT(*) FILTER (WHERE entered = TRUE) AS entered_count,
			COUNT(*) FILTER (WHERE payment_status = 'paid') AS total_paid_tickets,
			COALESCE(SUM(COALESCE(purchase_price_cents, ROUND(COALESCE(purchase_price, 0) * 100)::BIGINT)) FILTER (WHERE payment_status = 'paid'), 0) AS total_revenue_cents
		FROM guest
		WHERE party_id = $1`
	var s models.PartyStats
	var revCents int64
	if err := r.pool.QueryRow(ctx, q, partyID).Scan(&s.TotalInvited, &s.EnteredCount, &s.TotalPaidTickets, &revCents); err != nil {
		return s, err
	}
	s.NotEnteredCount = s.TotalInvited - s.EnteredCount
	if s.TotalInvited > 0 {
		s.PercentageEntered = float64(int64((float64(s.EnteredCount)/float64(s.TotalInvited))*10000+0.5)) / 100.0
	}
	s.TotalRevenue = float64(revCents) / 100.0
	return s, nil
}

// --- Guests ---

const guestSelectCols = `g.id, g.name, g.qr_hash, g.entered, g.check_in_time, g.party_id, g.added_by_user_id,
	COALESCE(au.username, 'N/A'), g.payment_status, g.payment_provider, g.payment_charge_id,
	g.payment_token, g.pix_qr_code_filename, g.pix_emv_code, g.pix_created_at, g.pix_expires_at,
	g.payment_ticket_url, g.payment_idempotency_key, g.purchase_link_id, g.purchased_by_user_id,
	pu.username, COALESCE(g.purchase_price_cents, CASE WHEN g.purchase_price IS NOT NULL THEN ROUND(g.purchase_price * 100)::BIGINT END)`

func scanGuest(row pgx.Row) (*models.Guest, error) {
	var g models.Guest
	err := row.Scan(
		&g.ID, &g.Name, &g.QRHash, &g.Entered, &g.CheckInTime, &g.PartyID, &g.AddedByUserID,
		&g.AddedByUsername, &g.PaymentStatus, &g.PaymentProvider, &g.PaymentChargeID,
		&g.PaymentToken, &g.PixQRCodeFilename, &g.PixEMVCode, &g.PixCreatedAt, &g.PixExpiresAt,
		&g.PaymentTicketURL, &g.PaymentIdempotencyKey, &g.PurchaseLinkID, &g.PurchasedByUserID,
		&g.PurchasedByUsername, &g.PurchasePriceCents,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (r *Repo) CreateFreeGuest(ctx context.Context, partyID, addedByID int64, name string, purchasedByID *int64, paymentStatus string, priceCents int64) (*models.Guest, error) {
	qrHash, err := r.generateUniqueCode(ctx, "guest", "qr_hash", 32, mixedAlphaNum)
	if err != nil {
		return nil, err
	}
	const q = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status, purchased_by_user_id, purchase_price, purchase_price_cents)
		VALUES ($1, $2, FALSE, $3, $4, $5, $6, $7, $8)
		RETURNING id`
	var id int64
	if err := r.pool.QueryRow(ctx, q, name, qrHash, partyID, addedByID, paymentStatus, purchasedByID, float64(priceCents)/100.0, priceCents).Scan(&id); err != nil {
		return nil, err
	}
	return r.GetGuestByID(ctx, id)
}

type PaymentChargeParams struct {
	Provider       string
	ChargeID       string
	PaymentToken   string
	QRFilename     string
	EMVCode        string
	ExpiresAt      *time.Time
	TicketURL      *string
	IdempotencyKey *string
	PriceCents     int64
}

func (r *Repo) CreatePendingOwnerInviteGuest(ctx context.Context, partyID, addedByID int64, name, provider, paymentToken string, priceCents int64) (*models.Guest, error) {
	qrHash, err := r.generateUniqueCode(ctx, "guest", "qr_hash", 32, mixedAlphaNum)
	if err != nil {
		return nil, err
	}
	purchaseLink, err := r.generateUniqueCode(ctx, "guest", "purchase_link_id", 24, upperAlphaNum)
	if err != nil {
		return nil, err
	}
	const q = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
			payment_provider, payment_token, purchase_link_id, purchase_price, purchase_price_cents)
		VALUES ($1, $2, FALSE, $3, $4, 'pending_owner_invite', $5, $6, $7, $8, $9)
		RETURNING id`
	var id int64
	if err := r.pool.QueryRow(ctx, q, name, qrHash, partyID, addedByID, provider, nullIfEmpty(paymentToken), purchaseLink, float64(priceCents)/100.0, priceCents).Scan(&id); err != nil {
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

func (r *Repo) CreatePaymentGuest(ctx context.Context, partyID, addedByID int64, name, qrHash, paymentStatus string, p PaymentChargeParams, purchasedByID *int64, withPurchaseLink bool) (*models.Guest, error) {
	if qrHash == "" {
		var err error
		qrHash, err = r.GenerateGuestQRHash(ctx)
		if err != nil {
			return nil, err
		}
	}
	var purchaseLink *string
	if withPurchaseLink {
		pl, err := r.generateUniqueCode(ctx, "guest", "purchase_link_id", 24, upperAlphaNum)
		if err != nil {
			return nil, err
		}
		purchaseLink = &pl
	}
	const q = `
		INSERT INTO guest (name, qr_hash, entered, party_id, added_by_user_id, payment_status,
			payment_provider, payment_charge_id, payment_token, pix_qr_code_filename, pix_emv_code,
			pix_created_at, pix_expires_at, payment_ticket_url, payment_idempotency_key,
			purchase_link_id, purchased_by_user_id, purchase_price, purchase_price_cents)
		VALUES ($1, $2, FALSE, $3, $4, $5, $6, $7, $8, $9, $10, NOW(), $11, $12, $13, $14, $15, $16, $17)
		RETURNING id`
	var id int64
	if err := r.pool.QueryRow(ctx, q,
		name, qrHash, partyID, addedByID, paymentStatus,
		p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken), p.QRFilename, p.EMVCode,
		p.ExpiresAt, p.TicketURL, p.IdempotencyKey,
		purchaseLink, purchasedByID, float64(p.PriceCents)/100.0, p.PriceCents,
	).Scan(&id); err != nil {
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
		"added_by":       "au.username",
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
			AND ($3 <= 0 OR payment_status IN ('paid', 'not_applicable'))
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
	if ticketPriceCents > 0 && g.PaymentStatus != "paid" && g.PaymentStatus != "not_applicable" {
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
			purchase_price = $11, purchase_price_cents = $12
		WHERE id = $13`
	_, err := r.pool.Exec(ctx, q,
		name, status, p.Provider, p.ChargeID, nullIfEmpty(p.PaymentToken),
		p.QRFilename, p.EMVCode, p.ExpiresAt, p.TicketURL, p.IdempotencyKey,
		float64(p.PriceCents)/100.0, p.PriceCents, guestID,
	)
	return err
}

func (r *Repo) MarkGuestPaid(ctx context.Context, guestID int64, fallbackPriceCents int64) (bool, error) {
	const q = `
		UPDATE guest
		SET payment_status = 'paid',
			purchase_price = COALESCE(purchase_price, $1),
			purchase_price_cents = COALESCE(purchase_price_cents, $2)
		WHERE id = $3 AND payment_status <> 'paid'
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
	Guest     models.Guest
	PartyName string
}

func (r *Repo) ListUserPurchasedTickets(ctx context.Context, userID int64) ([]UserTicket, error) {
	const q = `
		SELECT g.id, g.name, g.qr_hash, g.entered, g.check_in_time, g.party_id, g.added_by_user_id,
			g.payment_status, g.payment_provider, g.payment_charge_id, g.payment_token,
			g.pix_qr_code_filename, g.pix_emv_code, g.pix_created_at, g.pix_expires_at,
			g.payment_ticket_url, g.payment_idempotency_key,
			g.purchase_link_id, g.purchased_by_user_id,
			COALESCE(g.purchase_price_cents, CASE WHEN g.purchase_price IS NOT NULL THEN ROUND(g.purchase_price * 100)::BIGINT END),
			p.name
		FROM guest g
		JOIN party p ON p.id = g.party_id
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
			&t.PartyName,
		); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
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
	for i := 0; i < 20; i++ {
		code := randomFromAlphabet(length, alphabet)
		q := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE %s = $1)`, table, column)
		var exists bool
		if err := r.pool.QueryRow(ctx, q, code).Scan(&exists); err != nil {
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

func (r *Repo) RevokeAllUserSessions(ctx context.Context, userID int64) error {
	const q = `UPDATE refresh_session SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`
	_, err := r.pool.Exec(ctx, q, userID)
	return err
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
