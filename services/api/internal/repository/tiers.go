package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

var (
	ErrTierCycle             = errors.New("ticket tier activation chain cannot contain cycles")
	ErrTierUnavailable       = errors.New("ticket tier is not available for purchase")
	ErrTierCapacityExceeded  = errors.New("ticket tier stock exceeded")
	ErrCouponInvalid         = errors.New("promo coupon is invalid or expired")
	ErrCouponUsageExceeded   = errors.New("promo coupon usage limit exceeded")
	ErrCouponNotApplicable   = errors.New("promo coupon does not apply to selected tickets")
)

const ticketTierCols = `id, party_id, name, description, price_cents, max_quantity, starts_at, ends_at,
	activates_after_tier_id, sort_order, is_active, created_at`

func scanTicketTier(row pgx.Row) (*models.TicketTier, error) {
	var t models.TicketTier
	err := row.Scan(
		&t.ID, &t.PartyID, &t.Name, &t.Description, &t.PriceCents, &t.MaxQuantity,
		&t.StartsAt, &t.EndsAt, &t.ActivatesAfterTierID, &t.SortOrder, &t.IsActive, &t.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *Repo) GetTicketTierByID(ctx context.Context, partyID, tierID int64) (*models.TicketTier, error) {
	q := `SELECT ` + ticketTierCols + ` FROM ticket_tier WHERE id = $1 AND party_id = $2`
	return scanTicketTier(r.pool.QueryRow(ctx, q, tierID, partyID))
}

func (r *Repo) CreateTicketTier(ctx context.Context, t models.TicketTier) (*models.TicketTier, error) {
	if t.ActivatesAfterTierID != nil {
		if _, err := r.GetTicketTierByID(ctx, t.PartyID, *t.ActivatesAfterTierID); err != nil {
			return nil, err
		}
	}
	const q = `
		INSERT INTO ticket_tier (party_id, name, description, price_cents, max_quantity,
			starts_at, ends_at, activates_after_tier_id, sort_order, is_active)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING ` + ticketTierCols
	return scanTicketTier(r.pool.QueryRow(ctx, q,
		t.PartyID, t.Name, t.Description, t.PriceCents, t.MaxQuantity,
		t.StartsAt, t.EndsAt, t.ActivatesAfterTierID, t.SortOrder, t.IsActive,
	))
}

func (r *Repo) UpdateTicketTier(ctx context.Context, t models.TicketTier) (*models.TicketTier, error) {
	if t.ActivatesAfterTierID != nil {
		if *t.ActivatesAfterTierID == t.ID {
			return nil, ErrTierCycle
		}
		if err := r.ensureNoTierCycle(ctx, t.PartyID, t.ID, *t.ActivatesAfterTierID); err != nil {
			return nil, err
		}
	}
	const q = `
		UPDATE ticket_tier
		SET name = $1, description = $2, price_cents = $3, max_quantity = $4,
			starts_at = $5, ends_at = $6, activates_after_tier_id = $7, sort_order = $8, is_active = $9
		WHERE id = $10 AND party_id = $11
		RETURNING ` + ticketTierCols
	return scanTicketTier(r.pool.QueryRow(ctx, q,
		t.Name, t.Description, t.PriceCents, t.MaxQuantity,
		t.StartsAt, t.EndsAt, t.ActivatesAfterTierID, t.SortOrder, t.IsActive,
		t.ID, t.PartyID,
	))
}

func (r *Repo) DeleteTicketTier(ctx context.Context, partyID, tierID int64) (bool, error) {
	tag, err := r.pool.Exec(ctx, `DELETE FROM ticket_tier WHERE id = $1 AND party_id = $2`, tierID, partyID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *Repo) ensureNoTierCycle(ctx context.Context, partyID, tierID, candidatePrevID int64) error {
	rows, err := r.pool.Query(ctx, `SELECT id, activates_after_tier_id FROM ticket_tier WHERE party_id = $1`, partyID)
	if err != nil {
		return err
	}
	defer rows.Close()

	prevMap := make(map[int64]*int64)
	for rows.Next() {
		var id int64
		var prev *int64
		if err := rows.Scan(&id, &prev); err != nil {
			return err
		}
		prevMap[id] = prev
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, ok := prevMap[candidatePrevID]; !ok {
		return ErrNotFound
	}

	cur := &candidatePrevID
	for steps := 0; cur != nil && steps <= len(prevMap)+1; steps++ {
		if *cur == tierID {
			return ErrTierCycle
		}
		cur = prevMap[*cur]
	}
	return nil
}

func (r *Repo) ListTicketTiersWithStatus(ctx context.Context, partyID int64, now time.Time) ([]models.TicketTierStatus, error) {
	return r.listTicketTiersWithStatusQ(ctx, r.pool, partyID, now, false)
}

func (r *Repo) listTicketTiersWithStatusQ(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, partyID int64, now time.Time, forUpdate bool) ([]models.TicketTierStatus, error) {
	tierSQL := `SELECT ` + ticketTierCols + ` FROM ticket_tier WHERE party_id = $1 ORDER BY sort_order ASC, id ASC`
	if forUpdate {
		tierSQL += ` FOR UPDATE`
	}
	rows, err := q.Query(ctx, tierSQL, partyID)
	if err != nil {
		return nil, err
	}
	var tiers []models.TicketTier
	for rows.Next() {
		t, err := scanTicketTier(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tiers = append(tiers, *t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tiers) == 0 {
		return nil, nil
	}

	countRows, err := q.Query(ctx, `
		SELECT ticket_tier_id, COUNT(*)
		FROM guest
		WHERE party_id = $1
		  AND ticket_tier_id IS NOT NULL
		  AND payment_status NOT IN ('failed', 'refunded')
		  AND NOT (payment_status IN ('pending', 'pending_owner_invite')
		           AND pix_expires_at IS NOT NULL AND pix_expires_at <= $2)
		GROUP BY ticket_tier_id`, partyID, now)
	if err != nil {
		return nil, err
	}
	soldByTier := make(map[int64]int)
	for countRows.Next() {
		var tid int64
		var cnt int
		if err := countRows.Scan(&tid, &cnt); err != nil {
			countRows.Close()
			return nil, err
		}
		soldByTier[tid] = cnt
	}
	countRows.Close()
	if err := countRows.Err(); err != nil {
		return nil, err
	}

	return computeTierStatuses(tiers, soldByTier, now), nil
}

func computeTierStatuses(tiers []models.TicketTier, soldByTier map[int64]int, now time.Time) []models.TicketTierStatus {
	out := make([]models.TicketTierStatus, len(tiers))
	byID := make(map[int64]*models.TicketTierStatus, len(tiers))

	for i, t := range tiers {
		sold := soldByTier[t.ID]
		var rem *int
		if t.MaxQuantity != nil {
			v := max(0, *t.MaxQuantity-sold)
			rem = &v
		}
		out[i] = models.TicketTierStatus{
			TicketTier: t,
			SoldCount:  sold,
			Remaining:  rem,
		}
		byID[t.ID] = &out[i]
	}

	visiting := make(map[int64]bool)
	var resolve func(st *models.TicketTierStatus) string
	resolve = func(st *models.TicketTierStatus) string {
		if st.AvailabilityState != "" {
			return st.AvailabilityState
		}
		if !st.IsActive {
			st.AvailabilityState = models.TierStateInactive
			return st.AvailabilityState
		}
		if st.EndsAt != nil && !now.Before(*st.EndsAt) {
			st.AvailabilityState = models.TierStateEnded
			return st.AvailabilityState
		}
		if st.MaxQuantity != nil && st.SoldCount >= *st.MaxQuantity {
			st.AvailabilityState = models.TierStateSoldOut
			return st.AvailabilityState
		}
		if st.ActivatesAfterTierID != nil && !visiting[st.ID] {
			if prev, ok := byID[*st.ActivatesAfterTierID]; ok {
				visiting[st.ID] = true
				prevState := resolve(prev)
				delete(visiting, st.ID)
				if prevState != models.TierStateSoldOut && prevState != models.TierStateEnded && prevState != models.TierStateInactive {
					st.AvailabilityState = models.TierStateWaitingPrevious
					return st.AvailabilityState
				}
			}
		}
		if st.StartsAt != nil && now.Before(*st.StartsAt) {
			st.AvailabilityState = models.TierStateScheduled
			return st.AvailabilityState
		}
		st.AvailabilityState = models.TierStateOpen
		return st.AvailabilityState
	}

	for i := range out {
		resolve(&out[i])
	}
	return out
}
