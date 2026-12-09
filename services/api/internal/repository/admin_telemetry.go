package repository

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/muriloscolari/attendancemanager/api/internal/telemetry"
)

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
