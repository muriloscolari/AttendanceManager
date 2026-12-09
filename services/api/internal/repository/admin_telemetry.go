package repository

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muriloscolari/attendancemanager/api/internal/telemetry"
)

func (r *Repo) PoolStats() *pgxpool.Stat {
	return r.pool.Stat()
}

func (r *Repo) RecordTrafficBatch(ctx context.Context, counts map[telemetry.DayPath]int64, visitors []telemetry.DayVisitor) error {
	if len(counts) == 0 && len(visitors) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		newVisitorsByDay := make(map[string]int64)
		for _, v := range visitors {
			tag, err := tx.Exec(ctx,
				`INSERT INTO site_visitor_daily (day, visitor_hash) VALUES ($1::date, $2) ON CONFLICT (day, visitor_hash) DO NOTHING`,
				v.Day, v.VisitorHash,
			)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				newVisitorsByDay[v.Day]++
			}
		}

		for dp, views := range counts {
			if _, err := tx.Exec(ctx, `
				INSERT INTO site_traffic_daily (day, path_group, page_views, unique_visitors)
				VALUES ($1::date, $2, $3, 0)
				ON CONFLICT (day, path_group) DO UPDATE
				SET page_views = site_traffic_daily.page_views + EXCLUDED.page_views`,
				dp.Day, dp.PathGroup, views,
			); err != nil {
				return err
			}
		}

		for day, uniq := range newVisitorsByDay {
			if uniq <= 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO site_traffic_daily (day, path_group, page_views, unique_visitors)
				VALUES ($1::date, '_daily_total', 0, $2)
				ON CONFLICT (day, path_group) DO UPDATE
				SET unique_visitors = site_traffic_daily.unique_visitors + EXCLUDED.unique_visitors`,
				day, uniq,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

type AdminOverview struct {
	PageViewsToday      int64 `json:"page_views_today"`
	UniqueVisitorsToday int64 `json:"unique_visitors_today"`
	PageViews7d         int64 `json:"page_views_7d"`
	UniqueVisitors7d    int64 `json:"unique_visitors_7d"`
	PageViews30d        int64 `json:"page_views_30d"`
	UniqueVisitors30d   int64 `json:"unique_visitors_30d"`
	PageViewsTotal      int64 `json:"page_views_total"`
	UniqueVisitorsTotal int64 `json:"unique_visitors_total"`

	UsersTotal          int64 `json:"users_total"`
	Users7d             int64 `json:"users_7d"`
	Users30d            int64 `json:"users_30d"`
	VerifiedUsersTotal  int64 `json:"verified_users_total"`
	MPConnectedAccounts int64 `json:"mp_connected_accounts"`

	PartiesTotal     int64 `json:"parties_total"`
	Parties7d        int64 `json:"parties_7d"`
	PartiesPaidTotal int64 `json:"parties_paid_total"`

	GuestsTotal         int64 `json:"guests_total"`
	CheckedInTotal      int64 `json:"checked_in_total"`
	PaidGuestsTotal     int64 `json:"paid_guests_total"`
	PaidOrdersTotal     int64 `json:"paid_orders_total"`
	GrossChargedCents   int64 `json:"gross_charged_cents"`
	NetRevenueCents     int64 `json:"net_revenue_cents"`
	ServiceFeesCents    int64 `json:"service_fees_cents"`
	PlatformFeesCents   int64 `json:"platform_fees_cents"`
	PixFeesCents        int64 `json:"pix_fees_cents"`
	PendingOrdersCount  int64 `json:"pending_orders_count"`
	PendingOrdersCents  int64 `json:"pending_orders_cents"`
	RefundedOrdersCount int64 `json:"refunded_orders_count"`
}

type AdminDailyPoint struct {
	Day              string `json:"day"`
	PageViews        int64  `json:"page_views"`
	UniqueVisitors   int64  `json:"unique_visitors"`
	Signups          int64  `json:"signups"`
	PaidOrders       int64  `json:"paid_orders"`
	NetRevenueCents  int64  `json:"net_revenue_cents"`
	ServiceFeesCents int64  `json:"service_fees_cents"`
}

type AdminPathGroupStat struct {
	PathGroup string `json:"path_group"`
	PageViews int64  `json:"page_views"`
}

type AdminTopParty struct {
	ID               int64     `json:"id"`
	Name             string    `json:"name"`
	OwnerName        string    `json:"owner_name"`
	TicketPriceCents int64     `json:"ticket_price_cents"`
	PaidTickets      int64     `json:"paid_tickets"`
	EnteredCount     int64     `json:"entered_count"`
	NetRevenueCents  int64     `json:"net_revenue_cents"`
	ServiceFeesCents int64     `json:"service_fees_cents"`
	CreatedAt        time.Time `json:"created_at"`
}

type AdminUserRow struct {
	ID           int64     `json:"id"`
	DisplayName  string    `json:"display_name"`
	Email        string    `json:"email"`
	Verified     bool      `json:"verified"`
	HasMP        bool      `json:"has_mp"`
	MPLabel      string    `json:"mp_label"`
	PartiesCount int64     `json:"parties_count"`
	CreatedAt    time.Time `json:"created_at"`
}

type AdminPartyRow struct {
	ID               int64     `json:"id"`
	Name             string    `json:"name"`
	OwnerName        string    `json:"owner_name"`
	OwnerEmail       string    `json:"owner_email"`
	TicketPriceCents int64     `json:"ticket_price_cents"`
	GuestCount       int64     `json:"guest_count"`
	PaidCount        int64     `json:"paid_count"`
	EnteredCount     int64     `json:"entered_count"`
	NetRevenueCents  int64     `json:"net_revenue_cents"`
	AllowPublic      bool      `json:"allow_public"`
	SalesPaused      bool      `json:"sales_paused"`
	CreatedAt        time.Time `json:"created_at"`
}

type AdminOrderRow struct {
	ID               int64      `json:"id"`
	PartyID          int64      `json:"party_id"`
	PartyName        string     `json:"party_name"`
	BuyerName        string     `json:"buyer_name"`
	BuyerEmail       string     `json:"buyer_email"`
	Quantity         int        `json:"quantity"`
	TotalPriceCents  int64      `json:"total_price_cents"`
	ServiceFeeCents  int64      `json:"service_fee_cents"`
	PlatformFeeCents int64      `json:"platform_fee_cents"`
	PixFeeCents      int64      `json:"pix_fee_cents"`
	PaymentStatus    string     `json:"payment_status"`
	PaymentProvider  string     `json:"payment_provider"`
	CreatedAt        time.Time  `json:"created_at"`
	PaidAt           *time.Time `json:"paid_at,omitempty"`
}

func (r *Repo) GetAdminOverview(ctx context.Context, loc *time.Location) (AdminOverview, error) {
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	today := now.Format("2006-01-02")
	d7 := now.AddDate(0, 0, -6).Format("2006-01-02")
	d30 := now.AddDate(0, 0, -29).Format("2006-01-02")

	var ov AdminOverview
	if err := r.pool.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(page_views) FILTER (WHERE day = $1::date), 0),
			COALESCE(SUM(unique_visitors) FILTER (WHERE day = $1::date), 0),
			COALESCE(SUM(page_views) FILTER (WHERE day >= $2::date), 0),
			COALESCE(SUM(unique_visitors) FILTER (WHERE day >= $2::date), 0),
			COALESCE(SUM(page_views) FILTER (WHERE day >= $3::date), 0),
			COALESCE(SUM(unique_visitors) FILTER (WHERE day >= $3::date), 0),
			COALESCE(SUM(page_views), 0),
			COALESCE(SUM(unique_visitors), 0)
		FROM site_traffic_daily`, today, d7, d30,
	).Scan(
		&ov.PageViewsToday, &ov.UniqueVisitorsToday,
		&ov.PageViews7d, &ov.UniqueVisitors7d,
		&ov.PageViews30d, &ov.UniqueVisitors30d,
		&ov.PageViewsTotal, &ov.UniqueVisitorsTotal,
	); err != nil {
		return ov, err
	}

	if err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE created_at >= NOW() - INTERVAL '7 days'),
			COUNT(*) FILTER (WHERE created_at >= NOW() - INTERVAL '30 days'),
			COUNT(*) FILTER (WHERE email_verified_at IS NOT NULL)
		FROM "user"`,
	).Scan(&ov.UsersTotal, &ov.Users7d, &ov.Users30d, &ov.VerifiedUsersTotal); err != nil {
		return ov, err
	}

	if err := r.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM mercado_pago_account WHERE is_active = TRUE`,
	).Scan(&ov.MPConnectedAccounts); err != nil {
		return ov, err
	}

	if err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE created_at >= NOW() - INTERVAL '7 days'),
			COUNT(*) FILTER (WHERE COALESCE(ticket_price_cents, 0) > 0)
		FROM party`,
	).Scan(&ov.PartiesTotal, &ov.Parties7d, &ov.PartiesPaidTotal); err != nil {
		return ov, err
	}

	var gSvc, gPlat, gPix int64
	if err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COUNT(*) FILTER (WHERE entered = TRUE),
			COUNT(*) FILTER (WHERE payment_status = 'paid'),
			COALESCE(SUM(COALESCE(purchase_price_cents, ROUND(COALESCE(purchase_price, 0) * 100)::BIGINT)) FILTER (WHERE payment_status = 'paid'), 0),
			COALESCE(SUM(COALESCE(service_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0),
			COALESCE(SUM(COALESCE(platform_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0),
			COALESCE(SUM(COALESCE(pix_fee_cents, 0)) FILTER (WHERE payment_status = 'paid' AND order_id IS NULL), 0)
		FROM guest`,
	).Scan(&ov.GuestsTotal, &ov.CheckedInTotal, &ov.PaidGuestsTotal, &ov.NetRevenueCents, &gSvc, &gPlat, &gPix); err != nil {
		return ov, err
	}

	var oSvc, oPlat, oPix int64
	if err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE payment_status = 'paid'),
			COALESCE(SUM(COALESCE(service_fee_cents, 0)) FILTER (WHERE payment_status = 'paid'), 0),
			COALESCE(SUM(COALESCE(platform_fee_cents, 0)) FILTER (WHERE payment_status = 'paid'), 0),
			COALESCE(SUM(COALESCE(pix_fee_cents, 0)) FILTER (WHERE payment_status = 'paid'), 0),
			COUNT(*) FILTER (WHERE payment_status = 'pending'),
			COALESCE(SUM(total_price_cents) FILTER (WHERE payment_status = 'pending'), 0),
			COUNT(*) FILTER (WHERE payment_status = 'refunded')
		FROM ticket_order`,
	).Scan(&ov.PaidOrdersTotal, &oSvc, &oPlat, &oPix, &ov.PendingOrdersCount, &ov.PendingOrdersCents, &ov.RefundedOrdersCount); err != nil {
		return ov, err
	}

	ov.ServiceFeesCents = gSvc + oSvc
	ov.PlatformFeesCents = gPlat + oPlat
	ov.PixFeesCents = gPix + oPix
	ov.GrossChargedCents = ov.NetRevenueCents + ov.ServiceFeesCents
	return ov, nil
}

func (r *Repo) GetAdminDailySeries(ctx context.Context, days int, loc *time.Location) ([]AdminDailyPoint, error) {
	if days < 1 {
		days = 7
	}
	if days > 90 {
		days = 90
	}
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	start := now.AddDate(0, 0, -(days - 1))
	startStr := start.Format("2006-01-02")

	byDay := make(map[string]*AdminDailyPoint, days)
	order := make([]string, 0, days)
	for i := 0; i < days; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		byDay[d] = &AdminDailyPoint{Day: d}
		order = append(order, d)
	}

	tRows, err := r.pool.Query(ctx, `
		SELECT to_char(day, 'YYYY-MM-DD'), COALESCE(SUM(page_views), 0), COALESCE(SUM(unique_visitors), 0)
		FROM site_traffic_daily
		WHERE day >= $1::date
		GROUP BY day`, startStr)
	if err != nil {
		return nil, err
	}
	defer tRows.Close()
	for tRows.Next() {
		var d string
		var pv, uv int64
		if err := tRows.Scan(&d, &pv, &uv); err != nil {
			return nil, err
		}
		if p := byDay[d]; p != nil {
			p.PageViews = pv
			p.UniqueVisitors = uv
		}
	}

	uRows, err := r.pool.Query(ctx, `
		SELECT to_char((created_at AT TIME ZONE 'America/Sao_Paulo')::date, 'YYYY-MM-DD'), COUNT(*)
		FROM "user"
		WHERE (created_at AT TIME ZONE 'America/Sao_Paulo')::date >= $1::date
		GROUP BY 1`, startStr)
	if err != nil {
		return nil, err
	}
	defer uRows.Close()
	for uRows.Next() {
		var d string
		var cnt int64
		if err := uRows.Scan(&d, &cnt); err != nil {
			return nil, err
		}
		if p := byDay[d]; p != nil {
			p.Signups = cnt
		}
	}

	oRows, err := r.pool.Query(ctx, `
		SELECT to_char((COALESCE(paid_at, created_at) AT TIME ZONE 'America/Sao_Paulo')::date, 'YYYY-MM-DD'),
			COUNT(*),
			COALESCE(SUM(total_price_cents), 0),
			COALESCE(SUM(COALESCE(service_fee_cents, 0)), 0)
		FROM ticket_order
		WHERE payment_status = 'paid'
		  AND (COALESCE(paid_at, created_at) AT TIME ZONE 'America/Sao_Paulo')::date >= $1::date
		GROUP BY 1`, startStr)
	if err != nil {
		return nil, err
	}
	defer oRows.Close()
	for oRows.Next() {
		var d string
		var cnt, netCents, svcCents int64
		if err := oRows.Scan(&d, &cnt, &netCents, &svcCents); err != nil {
			return nil, err
		}
		if p := byDay[d]; p != nil {
			p.PaidOrders = cnt
			p.NetRevenueCents = netCents
			p.ServiceFeesCents = svcCents
		}
	}

	out := make([]AdminDailyPoint, 0, len(order))
	for _, d := range order {
		out = append(out, *byDay[d])
	}
	return out, nil
}

func (r *Repo) GetAdminPathGroups(ctx context.Context, days int, loc *time.Location) ([]AdminPathGroupStat, error) {
	if days < 1 {
		days = 30
	}
	if loc == nil {
		loc = time.UTC
	}
	startStr := time.Now().In(loc).AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	rows, err := r.pool.Query(ctx, `
		SELECT path_group, COALESCE(SUM(page_views), 0)
		FROM site_traffic_daily
		WHERE day >= $1::date AND path_group <> '_daily_total'
		GROUP BY path_group
		ORDER BY 2 DESC`, startStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminPathGroupStat
	for rows.Next() {
		var s AdminPathGroupStat
		if err := rows.Scan(&s.PathGroup, &s.PageViews); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *Repo) GetAdminTopParties(ctx context.Context, limit int) ([]AdminTopParty, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	rows, err := r.pool.Query(ctx, `
		SELECT
			p.id, p.name,
			COALESCE(NULLIF(TRIM(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')), ''), u.username, u.email),
			COALESCE(p.ticket_price_cents, ROUND(COALESCE(p.ticket_price, 0) * 100)::BIGINT),
			COUNT(g.id) FILTER (WHERE g.payment_status = 'paid'),
			COUNT(g.id) FILTER (WHERE g.entered = TRUE),
			COALESCE(SUM(COALESCE(g.purchase_price_cents, ROUND(COALESCE(g.purchase_price, 0) * 100)::BIGINT)) FILTER (WHERE g.payment_status = 'paid'), 0),
			COALESCE((SELECT SUM(COALESCE(o.service_fee_cents, 0)) FROM ticket_order o WHERE o.party_id = p.id AND o.payment_status = 'paid'), 0)
				+ COALESCE(SUM(COALESCE(g.service_fee_cents, 0)) FILTER (WHERE g.payment_status = 'paid' AND g.order_id IS NULL), 0),
			p.created_at
		FROM party p
		JOIN "user" u ON u.id = p.user_id
		LEFT JOIN guest g ON g.party_id = p.id
		GROUP BY p.id, u.first_name, u.last_name, u.username, u.email
		ORDER BY 7 DESC, 5 DESC, p.id DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminTopParty
	for rows.Next() {
		var row AdminTopParty
		if err := rows.Scan(&row.ID, &row.Name, &row.OwnerName, &row.TicketPriceCents, &row.PaidTickets, &row.EnteredCount, &row.NetRevenueCents, &row.ServiceFeesCents, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func escapeLikePattern(q string) string {
	s := strings.ToLower(strings.TrimSpace(q))
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return "%" + s + "%"
}

func (r *Repo) SearchAdminUsers(ctx context.Context, query string, limit int) ([]AdminUserRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	qStr := escapeLikePattern(query)
	rows, err := r.pool.Query(ctx, `
		SELECT
			u.id,
			COALESCE(NULLIF(TRIM(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')), ''), u.username, u.email),
			u.email,
			(u.email_verified_at IS NOT NULL),
			COALESCE(mp.is_active, FALSE),
			COALESCE(mp.mp_nickname, mp.mp_email, mp.mp_user_id, ''),
			(SELECT COUNT(*) FROM party p WHERE p.user_id = u.id),
			u.created_at
		FROM "user" u
		LEFT JOIN mercado_pago_account mp ON mp.user_id = u.id
		WHERE ($1 = '%%'
			OR lower(u.email) LIKE $1 ESCAPE '\'
			OR lower(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')) LIKE $1 ESCAPE '\'
			OR lower(COALESCE(u.username, '')) LIKE $1 ESCAPE '\')
		ORDER BY u.id DESC
		LIMIT $2`, qStr, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminUserRow
	for rows.Next() {
		var u AdminUserRow
		if err := rows.Scan(&u.ID, &u.DisplayName, &u.Email, &u.Verified, &u.HasMP, &u.MPLabel, &u.PartiesCount, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (r *Repo) SearchAdminParties(ctx context.Context, query string, limit int) ([]AdminPartyRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	qStr := escapeLikePattern(query)
	rows, err := r.pool.Query(ctx, `
		SELECT
			p.id, p.name,
			COALESCE(NULLIF(TRIM(COALESCE(u.first_name, '') || ' ' || COALESCE(u.last_name, '')), ''), u.username, u.email),
			u.email,
			COALESCE(p.ticket_price_cents, ROUND(COALESCE(p.ticket_price, 0) * 100)::BIGINT),
			COUNT(g.id),
			COUNT(g.id) FILTER (WHERE g.payment_status = 'paid'),
			COUNT(g.id) FILTER (WHERE g.entered = TRUE),
			COALESCE(SUM(COALESCE(g.purchase_price_cents, ROUND(COALESCE(g.purchase_price, 0) * 100)::BIGINT)) FILTER (WHERE g.payment_status = 'paid'), 0),
			p.allow_public_purchase,
			p.sales_paused,
			p.created_at
		FROM party p
		JOIN "user" u ON u.id = p.user_id
		LEFT JOIN guest g ON g.party_id = p.id
		WHERE ($1 = '%%' OR lower(p.name) LIKE $1 ESCAPE '\' OR lower(u.email) LIKE $1 ESCAPE '\')
		GROUP BY p.id, u.first_name, u.last_name, u.username, u.email
		ORDER BY p.id DESC
		LIMIT $2`, qStr, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminPartyRow
	for rows.Next() {
		var row AdminPartyRow
		if err := rows.Scan(&row.ID, &row.Name, &row.OwnerName, &row.OwnerEmail, &row.TicketPriceCents, &row.GuestCount, &row.PaidCount, &row.EnteredCount, &row.NetRevenueCents, &row.AllowPublic, &row.SalesPaused, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repo) SearchAdminOrders(ctx context.Context, query string, status string, limit int) ([]AdminOrderRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	qStr := escapeLikePattern(query)
	status = strings.ToLower(strings.TrimSpace(status))
	rows, err := r.pool.Query(ctx, `
		SELECT
			o.id, o.party_id, p.name,
			COALESCE(o.buyer_name, ''), COALESCE(o.buyer_email, ''),
			o.quantity, o.total_price_cents,
			COALESCE(o.service_fee_cents, 0),
			COALESCE(o.platform_fee_cents, 0),
			COALESCE(o.pix_fee_cents, 0),
			o.payment_status, o.payment_provider,
			o.created_at, o.paid_at
		FROM ticket_order o
		JOIN party p ON p.id = o.party_id
		WHERE ($1 = '%%' OR lower(p.name) LIKE $1 ESCAPE '\' OR lower(COALESCE(o.buyer_name, '')) LIKE $1 ESCAPE '\' OR lower(COALESCE(o.buyer_email, '')) LIKE $1 ESCAPE '\' OR lower(o.public_token) LIKE $1 ESCAPE '\')
		  AND ($2 = '' OR o.payment_status = $2)
		ORDER BY o.id DESC
		LIMIT $3`, qStr, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdminOrderRow
	for rows.Next() {
		var row AdminOrderRow
		if err := rows.Scan(&row.ID, &row.PartyID, &row.PartyName, &row.BuyerName, &row.BuyerEmail, &row.Quantity, &row.TotalPriceCents, &row.ServiceFeeCents, &row.PlatformFeeCents, &row.PixFeeCents, &row.PaymentStatus, &row.PaymentProvider, &row.CreatedAt, &row.PaidAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
