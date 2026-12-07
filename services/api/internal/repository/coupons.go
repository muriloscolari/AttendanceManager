package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

func NormalizeCouponCode(code string) string {
	return strings.ToUpper(strings.Join(strings.Fields(strings.TrimSpace(code)), ""))
}

// CalculateDiscountCents computes the discount in integer cents without floats.
// Percent discounts use half-up rounding and are capped at eligibleSubtotal.
func CalculateDiscountCents(coupon models.PromoCoupon, eligibleSubtotalCents int64) int64 {
	if eligibleSubtotalCents <= 0 || coupon.DiscountVal <= 0 {
		return 0
	}
	var discount int64
	switch coupon.DiscountType {
	case models.DiscountPercent:
		pct := coupon.DiscountVal
		if pct > 100 {
			pct = 100
		}
		discount = (eligibleSubtotalCents*pct + 50) / 100
	case models.DiscountFixedCents:
		discount = coupon.DiscountVal
	default:
		return 0
	}
	if discount > eligibleSubtotalCents {
		discount = eligibleSubtotalCents
	}
	if discount < 0 {
		return 0
	}
	return discount
}

const promoCouponCols = `id, party_id, code, promoter_name, discount_type, discount_value,
	max_uses, starts_at, ends_at, is_active, created_at`

func scanPromoCoupon(row pgx.Row) (*models.PromoCoupon, error) {
	var c models.PromoCoupon
	err := row.Scan(
		&c.ID, &c.PartyID, &c.Code, &c.PromoterName, &c.DiscountType, &c.DiscountVal,
		&c.MaxUses, &c.StartsAt, &c.EndsAt, &c.IsActive, &c.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *Repo) CreatePromoCoupon(ctx context.Context, c models.PromoCoupon) (*models.PromoCoupon, error) {
	c.Code = NormalizeCouponCode(c.Code)
	var createdID int64
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		const ins = `
			INSERT INTO promo_coupon (party_id, code, promoter_name, discount_type, discount_value,
				max_uses, starts_at, ends_at, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING id`
		if err := tx.QueryRow(ctx, ins,
			c.PartyID, c.Code, c.PromoterName, c.DiscountType, c.DiscountVal,
			c.MaxUses, c.StartsAt, c.EndsAt, c.IsActive,
		).Scan(&createdID); err != nil {
			return err
		}
		return replaceCouponTiersTx(ctx, tx, c.PartyID, createdID, c.TierIDs)
	})
	if err != nil {
		return nil, err
	}
	return r.GetPromoCouponByID(ctx, c.PartyID, createdID)
}

func (r *Repo) UpdatePromoCoupon(ctx context.Context, c models.PromoCoupon) (*models.PromoCoupon, error) {
	c.Code = NormalizeCouponCode(c.Code)
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		const upd = `
			UPDATE promo_coupon
			SET code = $1, promoter_name = $2, discount_type = $3, discount_value = $4,
				max_uses = $5, starts_at = $6, ends_at = $7, is_active = $8
			WHERE id = $9 AND party_id = $10`
		tag, err := tx.Exec(ctx, upd,
			c.Code, c.PromoterName, c.DiscountType, c.DiscountVal,
			c.MaxUses, c.StartsAt, c.EndsAt, c.IsActive,
			c.ID, c.PartyID,
		)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return replaceCouponTiersTx(ctx, tx, c.PartyID, c.ID, c.TierIDs)
	})
	if err != nil {
		return nil, err
	}
	return r.GetPromoCouponByID(ctx, c.PartyID, c.ID)
}

func replaceCouponTiersTx(ctx context.Context, tx pgx.Tx, partyID, couponID int64, tierIDs []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM promo_coupon_tier WHERE coupon_id = $1`, couponID); err != nil {
		return err
	}
	seen := make(map[int64]bool, len(tierIDs))
	for _, tid := range tierIDs {
		if tid <= 0 || seen[tid] {
			continue
		}
		seen[tid] = true
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ticket_tier WHERE id = $1 AND party_id = $2)`, tid, partyID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `INSERT INTO promo_coupon_tier (coupon_id, tier_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, couponID, tid); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) DeletePromoCoupon(ctx context.Context, partyID, couponID int64) (bool, error) {
	tag, err := r.pool.Exec(ctx, `DELETE FROM promo_coupon WHERE id = $1 AND party_id = $2`, couponID, partyID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *Repo) GetPromoCouponByID(ctx context.Context, partyID, couponID int64) (*models.PromoCoupon, error) {
	q := `SELECT ` + promoCouponCols + ` FROM promo_coupon WHERE id = $1 AND party_id = $2`
	c, err := scanPromoCoupon(r.pool.QueryRow(ctx, q, couponID, partyID))
	if err != nil {
		return nil, err
	}
	if err := r.hydrateCouponMeta(ctx, r.pool, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (r *Repo) GetPromoCouponByCode(ctx context.Context, partyID int64, code string) (*models.PromoCoupon, error) {
	return r.getPromoCouponByCodeQ(ctx, r.pool, partyID, code, false)
}

func (r *Repo) getPromoCouponByCodeQ(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, partyID int64, code string, forUpdate bool) (*models.PromoCoupon, error) {
	norm := NormalizeCouponCode(code)
	if norm == "" {
		return nil, ErrNotFound
	}
	sqlStr := `SELECT ` + promoCouponCols + ` FROM promo_coupon WHERE party_id = $1 AND upper(code) = $2`
	if forUpdate {
		sqlStr += ` FOR UPDATE`
	}
	c, err := scanPromoCoupon(q.QueryRow(ctx, sqlStr, partyID, norm))
	if err != nil {
		return nil, err
	}
	if err := r.hydrateCouponMeta(ctx, q, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (r *Repo) hydrateCouponMeta(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, c *models.PromoCoupon) error {
	rows, err := q.Query(ctx, `SELECT tier_id FROM promo_coupon_tier WHERE coupon_id = $1 ORDER BY tier_id`, c.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tid int64
		if err := rows.Scan(&tid); err != nil {
			return err
		}
		c.TierIDs = append(c.TierIDs, tid)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	const usedQ = `
		SELECT COUNT(*) FROM ticket_order
		WHERE coupon_id = $1
		  AND payment_status NOT IN ('failed', 'refunded', 'expired')
		  AND NOT (payment_status = 'pending' AND pix_expires_at IS NOT NULL AND pix_expires_at <= NOW())`
	return q.QueryRow(ctx, usedQ, c.ID).Scan(&c.UsedCount)
}

func (r *Repo) ListPromoCouponsByParty(ctx context.Context, partyID int64) ([]models.PromoCoupon, error) {
	q := `SELECT ` + promoCouponCols + ` FROM promo_coupon WHERE party_id = $1 ORDER BY created_at DESC, id DESC`
	rows, err := r.pool.Query(ctx, q, partyID)
	if err != nil {
		return nil, err
	}
	var list []models.PromoCoupon
	for rows.Next() {
		c, err := scanPromoCoupon(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, *c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		if err := r.hydrateCouponMeta(ctx, r.pool, &list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func (r *Repo) ListCouponStatsByParty(ctx context.Context, partyID int64) ([]models.CouponStats, error) {
	const q = `
		SELECT c.id, c.code, COALESCE(c.promoter_name, ''), c.discount_type, c.discount_value,
			COUNT(o.id) AS orders_count,
			COALESCE(SUM(o.quantity), 0) AS tickets_sold,
			COALESCE(SUM(o.discount_cents), 0) AS discount_cents,
			COALESCE(SUM(o.total_price_cents), 0) AS revenue_cents
		FROM promo_coupon c
		LEFT JOIN ticket_order o
			ON o.coupon_id = c.id
			AND o.payment_status IN ('paid', 'not_applicable')
		WHERE c.party_id = $1
		GROUP BY c.id, c.code, c.promoter_name, c.discount_type, c.discount_value
		ORDER BY tickets_sold DESC, revenue_cents DESC, c.code ASC`
	rows, err := r.pool.Query(ctx, q, partyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.CouponStats
	for rows.Next() {
		var s models.CouponStats
		if err := rows.Scan(
			&s.CouponID, &s.Code, &s.PromoterName, &s.DiscountType, &s.DiscountValue,
			&s.OrdersCount, &s.TicketsSold, &s.DiscountCents, &s.RevenueCents,
		); err != nil {
			return nil, err
		}
		s.RevenueFloat = float64(s.RevenueCents) / 100.0
		out = append(out, s)
	}
	return out, rows.Err()
}

// ValidateCouponForSubtotal checks coupon active state, date window, usage limit,
// and eligible subtotal, returning the discount in cents.
func ValidateCouponForSubtotal(c *models.PromoCoupon, subtotalByTier map[int64]int64, legacySubtotal int64, now time.Time) (int64, error) {
	if c == nil || !c.IsActive {
		return 0, ErrCouponInvalid
	}
	if c.StartsAt != nil && now.Before(*c.StartsAt) {
		return 0, ErrCouponInvalid
	}
	if c.EndsAt != nil && !now.Before(*c.EndsAt) {
		return 0, ErrCouponInvalid
	}
	if c.MaxUses != nil && c.UsedCount >= *c.MaxUses {
		return 0, ErrCouponUsageExceeded
	}

	var eligible int64
	if len(c.TierIDs) == 0 {
		eligible = legacySubtotal
		for _, v := range subtotalByTier {
			eligible += v
		}
	} else {
		allowed := make(map[int64]bool, len(c.TierIDs))
		for _, tid := range c.TierIDs {
			allowed[tid] = true
		}
		for tid, v := range subtotalByTier {
			if allowed[tid] {
				eligible += v
			}
		}
		if eligible == 0 {
			return 0, ErrCouponNotApplicable
		}
	}

	return CalculateDiscountCents(*c, eligible), nil
}
