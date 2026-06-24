package salopulse

import (
	"strings"
	"sync/atomic"
)

// dialectOverride lets the database/sql wrapper (or the host app) declare the
// active SQL dialect. When unset, events report "unknown" (mirroring the Ruby
// SDK's behavior outside of ActiveRecord).
var dialectOverride atomic.Value // string

// SetDatabaseDialect declares the active SQL dialect ("postgres", "mysql",
// "sqlite", "mssql"). It is honored by all subsequent CaptureSQL calls.
func SetDatabaseDialect(dialect string) {
	dialectOverride.Store(normalizeDialect(dialect))
}

// detectDialect resolves the dialect for a SQL event. It prefers an explicit
// override, otherwise returns "unknown" (the query string is accepted for
// future heuristic use and parity with the Ruby signature).
func detectDialect(_ string) string {
	if v, ok := dialectOverride.Load().(string); ok && v != "" {
		return v
	}
	return "unknown"
}

func normalizeDialect(d string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	switch {
	case strings.Contains(d, "postgres"), d == "pgx", d == "pq":
		return "postgres"
	case strings.Contains(d, "mysql"):
		return "mysql"
	case strings.Contains(d, "sqlite"):
		return "sqlite"
	case strings.Contains(d, "sqlserver"), strings.Contains(d, "mssql"):
		return "mssql"
	case d == "":
		return "unknown"
	default:
		return "unknown"
	}
}
