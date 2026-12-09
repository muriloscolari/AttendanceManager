package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

type CartItemInput struct {
	TierID *int64
	Names  []string
}

type CartOrderParams struct {
	PartyID        int64
	AddedByUserID  int64
	BuyerUserID    *int64
	BuyerName      string
	BuyerEmail     string
	BuyerTaxID     string
	BuyerCellphone string
	Provider       string
	CouponCode     string
	Items          []CartItemInput
	// LegacyUnitPriceCents is used only when Items have TierID == nil (events without tiers).
	LegacyUnitPriceCents int64
}

type resolvedCartGuest struct {
	Name      string
	QRHash    string
	TierID    *int64
	TierName  *string
	UnitCents int64
	NetCents  int64
	Eligible  bool
}

type resolvedCartItem struct {
	TierID    *int64
	TierName  string
	UnitCents int64
	Quantity  int
}

// CreateCartTicketOrder reserves capacity globally and per tier, validates any
// promo coupon, prorates discounts in integer cents, and inserts the order,
// order items, and guests atomically.
func (r *Repo) CreateCartTicketOrder(ctx context.Context, p CartOrderParams) (*models.TicketOrder, error) {
	totalSlots := 0
	for _, it := range p.Items {
		totalSlots += len(it.Names)
	}
	if totalSlots == 0 {
		return nil, errors.New("ticket order requires at least one guest")
	}

	qrHashes := make([]string, totalSlots)
	for i := range totalSlots {
		h, err := r.GenerateGuestQRHash(ctx)
		if err != nil {
			return nil, err
		}
		qrHashes[i] = h
	}
	publicToken := randomURLSafe(24)
	manageToken := randomURLSafe(24)
	normEmail := strings.ToLower(strings.TrimSpace(p.BuyerEmail))

	var orderID int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := r.checkCapacityTx(ctx, tx, p.PartyID, totalSlots); err != nil {
			return err
		}

		now := time.Now().UTC()
		statuses, err := r.listTicketTiersWithStatusQ(ctx, tx, p.PartyID, now, true)
		if err != nil {
			return err
		}
		tierByID := make(map[int64]models.TicketTierStatus, len(statuses))
		for _, st := range statuses {
			tierByID[st.ID] = st
		}

		var resolvedItems []resolvedCartItem
		var resolvedGuests []resolvedCartGuest
		subtotalByTier := make(map[int64]int64)
		var legacySubtotal int64
		var subtotalCents int64
		qrIdx := 0

		for _, it := range p.Items {
			if len(it.Names) == 0 {
				continue
			}
			if it.TierID == nil {
				if len(statuses) > 0 {
					return ErrTierUnavailable
				}
				unit := p.LegacyUnitPriceCents
				if unit < 0 {
					unit = 0
				}
				resolvedItems = append(resolvedItems, resolvedCartItem{
					TierID:    nil,
					TierName:  "Ingresso",
					UnitCents: unit,
					Quantity:  len(it.Names),
				})
				itemSub := unit * int64(len(it.Names))
				legacySubtotal += itemSub
				subtotalCents += itemSub
				for _, name := range it.Names {
					resolvedGuests = append(resolvedGuests, resolvedCartGuest{
						Name:      name,
						QRHash:    qrHashes[qrIdx],
						UnitCents: unit,
					})
					qrIdx++
				}
				continue
			}

			st, ok := tierByID[*it.TierID]
			if !ok {
				return ErrNotFound
			}
			if st.AvailabilityState != models.TierStateOpen {
				return ErrTierUnavailable
			}
			if st.Remaining != nil && len(it.Names) > *st.Remaining {
				return ErrTierCapacityExceeded
			}
			// Decrement in-memory remaining in case the same tier appears twice in Items.
			if st.Remaining != nil {
				rem := *st.Remaining - len(it.Names)
				st.Remaining = &rem
				tierByID[*it.TierID] = st
			}

			tierID := st.ID
			tierName := st.Name
			resolvedItems = append(resolvedItems, resolvedCartItem{
				TierID:    &tierID,
				TierName:  tierName,
				UnitCents: st.PriceCents,
				Quantity:  len(it.Names),
			})
			itemSub := st.PriceCents * int64(len(it.Names))
			subtotalByTier[tierID] += itemSub
			subtotalCents += itemSub
			for _, name := range it.Names {
				resolvedGuests = append(resolvedGuests, resolvedCartGuest{
					Name:      name,
					QRHash:    qrHashes[qrIdx],
					TierID:    &tierID,
					TierName:  &tierName,
					UnitCents: st.PriceCents,
				})
				qrIdx++
			}
		}

		var discountCents int64
		var couponID *int64
		var couponCodeSnap, promoterSnap *string
		allowedTiers := make(map[int64]bool)

		if normCode := NormalizeCouponCode(p.CouponCode); normCode != "" {
			coupon, err := r.getPromoCouponByCodeQ(ctx, tx, p.PartyID, normCode, true)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrCouponInvalid
				}
				return err
			}
			disc, err := ValidateCouponForSubtotal(coupon, subtotalByTier, legacySubtotal, now)
			if err != nil {
				return err
			}
			discountCents = disc
			couponID = &coupon.ID
			codeCopy := coupon.Code
			couponCodeSnap = &codeCopy
			promoterSnap = coupon.PromoterName
			for _, tid := range coupon.TierIDs {
				allowedTiers[tid] = true
			}
		}

		prorateDiscounts(resolvedGuests, discountCents, allowedTiers)
		totalCents := subtotalCents - discountCents

		status := "pending"
		guestStatus := "pending"
		var paidAt *time.Time
		if totalCents == 0 {
			status = "paid"
			guestStatus = "not_applicable"
			t := time.Now()
			paidAt = &t
		}

		unitPriceSnap := totalCents / int64(totalSlots)
		const insOrder = `
			INSERT INTO ticket_order (
				party_id, buyer_user_id, buyer_name, buyer_email, buyer_tax_id, buyer_cellphone,
				public_token, manage_token, quantity, unit_price_cents, subtotal_cents, discount_cents, total_price_cents,
				coupon_id, coupon_code_snapshot, promoter_name_snapshot,
				payment_status, payment_provider, paid_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
			RETURNING id`
		if err := tx.QueryRow(ctx, insOrder,
			p.PartyID, p.BuyerUserID, nullIfEmpty(strings.TrimSpace(p.BuyerName)), nullIfEmpty(normEmail),
			nullIfEmpty(strings.TrimSpace(p.BuyerTaxID)), nullIfEmpty(strings.TrimSpace(p.BuyerCellphone)),
			publicToken, manageToken, totalSlots, unitPriceSnap, subtotalCents, discountCents, totalCents,
			couponID, couponCodeSnap, promoterSnap,
			status, p.Provider, paidAt,
		).Scan(&orderID); err != nil {
			return err
		}

		const insItem = `
			INSERT INTO ticket_order_item (order_id, tier_id, tier_name_snapshot, unit_price_cents, quantity)
			VALUES ($1, $2, $3, $4, $5)`
		for _, item := range resolvedItems {
			if _, err := tx.Exec(ctx, insItem, orderID, item.TierID, item.TierName, item.UnitCents, item.Quantity); err != nil {
				return err
			}
		}

		const insGuest = `
			INSERT INTO guest (
				name, qr_hash, entered, party_id, added_by_user_id, payment_status,
				payment_provider, purchased_by_user_id, order_id, purchase_price, purchase_price_cents,
				ticket_tier_id, ticket_tier_name
			)
			VALUES ($1, $2, FALSE, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`
		for _, g := range resolvedGuests {
			if _, err := tx.Exec(ctx, insGuest,
				g.Name, g.QRHash, p.PartyID, p.AddedByUserID, guestStatus,
				p.Provider, p.BuyerUserID, orderID, float64(g.NetCents)/100.0, g.NetCents,
				g.TierID, g.TierName,
			); err != nil {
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

// prorateDiscounts distributes discountCents proportionally across eligible guests
// in integer cents so SUM(g.NetCents) == subtotal - discountCents exactly.
func prorateDiscounts(guests []resolvedCartGuest, discountCents int64, allowedTiers map[int64]bool) {
	var eligibleSum int64
	lastEligibleIdx := -1
	for i := range guests {
		eligible := len(allowedTiers) == 0 || (guests[i].TierID != nil && allowedTiers[*guests[i].TierID])
		guests[i].Eligible = eligible
		guests[i].NetCents = guests[i].UnitCents
		if eligible && guests[i].UnitCents > 0 {
			eligibleSum += guests[i].UnitCents
			lastEligibleIdx = i
		}
	}
	if discountCents <= 0 || eligibleSum <= 0 || lastEligibleIdx < 0 {
		return
	}
	remainingDiscount := discountCents
	for i := range guests {
		if !guests[i].Eligible || guests[i].UnitCents <= 0 {
			continue
		}
		var share int64
		if i == lastEligibleIdx {
			share = remainingDiscount
		} else {
			share = (discountCents * guests[i].UnitCents) / eligibleSum
		}
		if share > guests[i].UnitCents {
			share = guests[i].UnitCents
		}
		guests[i].NetCents = guests[i].UnitCents - share
		remainingDiscount -= share
	}
}

func (r *Repo) ListTicketOrderItems(ctx context.Context, orderID int64) ([]models.TicketOrderItem, error) {
	const q = `
		SELECT id, order_id, tier_id, tier_name_snapshot, unit_price_cents, quantity
		FROM ticket_order_item
		WHERE order_id = $1
		ORDER BY id ASC`
	rows, err := r.pool.Query(ctx, q, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.TicketOrderItem
	for rows.Next() {
		var it models.TicketOrderItem
		if err := rows.Scan(&it.ID, &it.OrderID, &it.TierID, &it.TierNameSnapshot, &it.UnitPriceCents, &it.Quantity); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (r *Repo) GetPendingTicketOrderByEmail(ctx context.Context, partyID int64, email string) (*models.TicketOrder, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return nil, ErrNotFound
	}
	q := `SELECT ` + ticketOrderCols + ` FROM ticket_order
		WHERE party_id = $1 AND buyer_user_id IS NULL AND lower(buyer_email) = $2 AND payment_status = 'pending'
		ORDER BY id DESC LIMIT 1`
	return scanTicketOrder(r.pool.QueryRow(ctx, q, partyID, norm))
}

func (r *Repo) ExpireStaleTicketOrdersByEmail(ctx context.Context, partyID int64, email string) error {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return nil
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE ticket_order SET payment_status = 'expired'
			WHERE party_id = $1 AND buyer_user_id IS NULL AND lower(buyer_email) = $2
			  AND payment_status = 'pending' AND pix_expires_at IS NOT NULL AND pix_expires_at <= NOW()
			RETURNING id`, partyID, norm)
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

// ClaimOrderEmailSend atomically marks email_sent_at so concurrent webhook and
// polling calls never send duplicate confirmation emails.
func (r *Repo) ClaimOrderEmailSend(ctx context.Context, orderID int64) (bool, error) {
	tag, err := r.pool.Exec(ctx, `UPDATE ticket_order SET email_sent_at = NOW() WHERE id = $1 AND email_sent_at IS NULL`, orderID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *Repo) ResetOrderEmailSend(ctx context.Context, orderID int64) error {
	_, err := r.pool.Exec(ctx, `UPDATE ticket_order SET email_sent_at = NULL WHERE id = $1`, orderID)
	return err
}

type RecoveredOrder struct {
	Order     models.TicketOrder
	PartyName string
	EventDate *time.Time
}

func (r *Repo) ListConfirmedOrdersByEmail(ctx context.Context, email string) ([]RecoveredOrder, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return nil, nil
	}
	q := `
		SELECT ` + prefixedTicketOrderCols("o") + `, p.name, p.event_date
		FROM ticket_order o
		JOIN party p ON p.id = o.party_id
		LEFT JOIN "user" u ON u.id = o.buyer_user_id
		WHERE (lower(o.buyer_email) = $1 OR lower(u.email) = $1)
		  AND o.payment_status IN ('paid', 'not_applicable')
		ORDER BY o.created_at DESC
		LIMIT 20`
	rows, err := r.pool.Query(ctx, q, norm)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RecoveredOrder
	for rows.Next() {
		var rec RecoveredOrder
		o := &rec.Order
		if err := rows.Scan(
			&o.ID, &o.PartyID, &o.BuyerUserID, &o.BuyerName, &o.BuyerEmail, &o.BuyerTaxID, &o.BuyerCellphone,
			&o.PublicToken, &o.ManageToken, &o.Quantity, &o.UnitPriceCents, &o.SubtotalCents, &o.DiscountCents, &o.TotalPriceCents,
			&o.CouponID, &o.CouponCodeSnapshot, &o.PromoterNameSnapshot,
			&o.PaymentStatus, &o.PaymentProvider, &o.PaymentChargeID, &o.PaymentToken, &o.PixQRCodeFilename, &o.PixEMVCode,
			&o.PixCreatedAt, &o.PixExpiresAt, &o.PaymentTicketURL, &o.PaymentIdempotencyKey, &o.CreatedAt, &o.PaidAt, &o.EmailSentAt,
			&o.ServiceFeeCents, &o.PlatformFeeCents, &o.PixFeeCents,
			&rec.PartyName, &rec.EventDate,
		); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func prefixedTicketOrderCols(alias string) string {
	parts := strings.Split(ticketOrderCols, ",")
	for i := range parts {
		parts[i] = alias + "." + strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ", ")
}

// ClaimGuestOrdersForUser links unowned guest-checkout orders matching a
// verified email address (e.g. Google OAuth) to userID.
func (r *Repo) ClaimGuestOrdersForUser(ctx context.Context, userID int64, verifiedEmail string) (int64, error) {
	norm := strings.ToLower(strings.TrimSpace(verifiedEmail))
	if norm == "" {
		return 0, nil
	}
	var claimed int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE ticket_order SET buyer_user_id = $1
			WHERE buyer_user_id IS NULL AND lower(buyer_email) = $2 AND payment_status IN ('paid', 'not_applicable')
			RETURNING id`, userID, norm)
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
		claimed = int64(len(ids))
		if len(ids) > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE guest SET purchased_by_user_id = $1
				WHERE order_id = ANY($2) AND purchased_by_user_id IS NULL`, userID, ids); err != nil {
				return err
			}
		}
		return nil
	})
	return claimed, err
}

// ClaimSingleOrderForUser links one guest-checkout order to userID (triggered by
// clicking the signed link inside the confirmation email).
func (r *Repo) ClaimSingleOrderForUser(ctx context.Context, orderID, userID int64) (bool, error) {
	claimed := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE ticket_order SET buyer_user_id = $1
			WHERE id = $2 AND buyer_user_id IS NULL AND payment_status IN ('paid', 'not_applicable')`, userID, orderID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		claimed = true
		_, err = tx.Exec(ctx, `
			UPDATE guest SET purchased_by_user_id = $1
			WHERE order_id = $2 AND purchased_by_user_id IS NULL`, userID, orderID)
		return err
	})
	return claimed, err
}
