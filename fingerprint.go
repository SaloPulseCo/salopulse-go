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

func Fingerprint(sql string) string {
	s := strings.ToLower(sql)
	s = fpQuoted.ReplaceAllString(s, "?")
	s = fpNumbers.ReplaceAllString(s, "?")
	s = fpInClause.ReplaceAllString(s, "in (?)")
	s = fpWhitespace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}
