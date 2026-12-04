package migrations

import "embed"

// SQLFiles contains every idempotent migration executed at application startup.
// Files are applied in lexicographic order.
//
//go:embed *.sql
var SQLFiles embed.FS
