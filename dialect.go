package salopulse

import (
	"strings"
	"sync/atomic"
)

var dialectOverride atomic.Value

func SetDatabaseDialect(dialect string) {
	dialectOverride.Store(normalizeDialect(dialect))
}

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
