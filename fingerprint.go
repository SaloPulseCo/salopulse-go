package salopulse

import (
	"regexp"
	"strings"
)

var (
	fpQuoted     = regexp.MustCompile(`'[^']*'`)
	fpNumbers    = regexp.MustCompile(`\b\d+(\.\d+)?\b`)
	fpInClause   = regexp.MustCompile(`(?i)\bin\s*\([^)]+\)`)
	fpWhitespace = regexp.MustCompile(`\s+`)
)

// Fingerprint normalizes a SQL string into a fingerprint used to group queries
// for N+1 detection. It mirrors Salopulse::LocalFingerprint.for: downcase,
// replace string literals and numeric literals with "?", collapse IN (...)
// clauses, and squeeze whitespace.
func Fingerprint(sql string) string {
	s := strings.ToLower(sql)
	s = fpQuoted.ReplaceAllString(s, "?")
	s = fpNumbers.ReplaceAllString(s, "?")
	s = fpInClause.ReplaceAllString(s, "in (?)")
	s = fpWhitespace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}
