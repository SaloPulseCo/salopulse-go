package salopulse

import (
	"strings"
	"sync/atomic"
)

var dialectOverride atomic.Value

// SetDatabaseDialect sets the dialect reported for queries captured with
// CaptureSQL ("postgres", "mysql", "sqlite", "mssql"). Drivers wrapped with
// WrapDriver or WrapConnector carry their own dialect.
func SetDatabaseDialect(dialect string) {
	dialectOverride.Store(normalizeDialect(dialect))
}

func defaultDialect() string {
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
	default:
		return "unknown"
	}
}
