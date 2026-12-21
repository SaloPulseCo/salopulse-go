package salopulse

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The obfuscator replaces literal values in a SQL statement with "?" before
// the query leaves the host application, so customer data that ends up inside
// a query (emails, names, tokens) is never sent to Salopulse.
//
// The statement is read in a single left-to-right pass per dialect, so a
// quote inside a comment or an identifier is not mistaken for the start of a
// string. When the structure cannot be trusted the rest of the statement is
// dropped: redacting too much is acceptable, leaking a value is not.
//
// It follows the Ruby SDK's SqlObfuscator rule for rule; sqlobfuscator_test.go
// holds outputs produced by that implementation.

const sqlPlaceholder = "?"

type sqlRules int

const (
	sqlStandard sqlRules = iota
	sqlPostgres
	sqlMySQL
	sqlMSSQL
)

var sqlInList = regexp.MustCompile(`(?i)\bin\s*\(\s*\?(?:\s*,\s*\?)*\s*\)`)

func sqlRulesFor(dialect string) (rules sqlRules, known bool) {
	switch dialect {
	case "postgres":
		return sqlPostgres, true
	case "mysql":
		return sqlMySQL, true
	case "mssql":
		return sqlMSSQL, true
	default:
		return sqlStandard, false
	}
}

func obfuscateSQL(sql, dialect string) string {
	text := sql
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, sqlPlaceholder)
	}
	text = replaceSQLStrings(text, dialect)
	text = replaceSQLHexNumbers(text)
	text = replaceSQLNumbers(text)
	return sqlInList.ReplaceAllStringFunc(text, func(m string) string { return m[:2] + " (?)" })
}

func replaceSQLStrings(text, dialect string) string {
	rules, known := sqlRulesFor(dialect)

	// Without a known dialect a backslash before a quote is ambiguous: it
	// ends the string in standard SQL and continues it in MySQL.
	if !known && strings.Contains(text, `\'`) {
		return cutAtFirstQuote(text, rules)
	}

	out, stray := scanSQLStrings(text, rules)
	// A quote that never closes means the statement was not read the way
	// the database reads it (unusual server settings, a wrong dialect), so
	// earlier "strings" may have been paired up wrongly as well.
	if stray {
		return cutAtFirstQuote(text, rules)
	}
	return out
}

// cutAtFirstQuote keeps the head of the statement and drops everything from
// the first quote on. Nothing before the first quote can be string content.
func cutAtFirstQuote(text string, rules sqlRules) string {
	quotes := "'"
	if rules == sqlMySQL {
		quotes = `'"`
	}
	idx := strings.IndexAny(text, quotes)
	if idx < 0 {
		return text
	}
	return text[:idx] + sqlPlaceholder
}

func scanSQLStrings(text string, rules sqlRules) (string, bool) {
	var b strings.Builder
	b.Grow(len(text))
	stray := false
	i := 0
	for i < len(text) {
		if end, ok := sqlKeepToken(text, i, rules); ok {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		if end, ok := sqlStringToken(text, i, rules); ok {
			b.WriteString(sqlPlaceholder)
			i = end
			continue
		}
		c := text[i]
		if c == '\'' || (c == '"' && rules == sqlMySQL) {
			stray = true
			b.WriteString(sqlPlaceholder)
			i++
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), stray
}

// sqlKeepToken recognizes comments and quoted identifiers, which are copied
// through untouched.
func sqlKeepToken(text string, i int, rules sqlRules) (int, bool) {
	c := text[i]
	switch {
	case c == '/' && i+1 < len(text) && text[i+1] == '*':
		if end := strings.Index(text[i+2:], "*/"); end >= 0 {
			return i + 2 + end + 2, true
		}
	case c == '-' && i+1 < len(text) && text[i+1] == '-':
		if rules == sqlMySQL {
			// In MySQL "--" only starts a comment when whitespace follows.
			if i+2 < len(text) && !isSQLSpace(text[i+2]) {
				return 0, false
			}
		}
		return sqlLineEnd(text, i), true
	case c == '#' && rules == sqlMySQL:
		return sqlLineEnd(text, i), true
	case c == '`' && rules == sqlMySQL:
		if end := strings.IndexByte(text[i+1:], '`'); end >= 0 {
			return i + 1 + end + 1, true
		}
	case c == '"' && rules != sqlMySQL:
		return matchSQLQuoted(text, i, '"', false)
	case c == '[' && rules == sqlMSSQL:
		if end := strings.IndexByte(text[i+1:], ']'); end >= 0 {
			return i + 1 + end + 1, true
		}
	}
	return 0, false
}

// sqlStringToken recognizes a string literal starting at i.
func sqlStringToken(text string, i int, rules sqlRules) (int, bool) {
	c := text[i]
	lower := c | 0x20
	next := byte(0)
	if i+1 < len(text) {
		next = text[i+1]
	}

	switch rules {
	case sqlMySQL:
		// A backslash escapes inside MySQL strings; a double-quoted token is
		// a string too.
		if (lower == 'b' || lower == 'x' || lower == 'n') && next == '\'' && sqlBoundaryBefore(text, i) {
			if end, ok := matchSQLQuoted(text, i+1, '\'', true); ok {
				return end, true
			}
		}
		if c == '\'' || c == '"' {
			return matchSQLQuoted(text, i, c, true)
		}
		return 0, false
	case sqlPostgres:
		// E'...' strings: a backslash escapes too.
		if lower == 'e' && next == '\'' && sqlBoundaryBefore(text, i) {
			if end, ok := matchSQLQuoted(text, i+1, '\'', true); ok {
				return end, true
			}
		}
	}

	if c == '$' && rules != sqlMSSQL {
		if end, ok := matchSQLDollarString(text, i); ok {
			return end, true
		}
	}

	// Standard SQL string, optionally prefixed (b'..', x'..', n'..', u&'..'):
	// only a doubled quote escapes a quote.
	if (lower == 'b' || lower == 'x' || lower == 'n') && next == '\'' && sqlBoundaryBefore(text, i) {
		if end, ok := matchSQLQuoted(text, i+1, '\'', false); ok {
			return end, true
		}
	}
	if lower == 'u' && next == '&' && i+2 < len(text) && text[i+2] == '\'' && sqlBoundaryBefore(text, i) {
		if end, ok := matchSQLQuoted(text, i+2, '\'', false); ok {
			return end, true
		}
	}
	if c == '\'' {
		return matchSQLQuoted(text, i, '\'', false)
	}
	return 0, false
}

// matchSQLQuoted reports where the quoted token opening at text[start] ends.
// A doubled quote is content; with backslash set, a backslash escapes the
// next character as well. It prefers the longest reading and, like the
// regular expression it mirrors, falls back to closing inside the last
// doubled quote when the token would otherwise never end.
func matchSQLQuoted(text string, start int, quote byte, backslash bool) (int, bool) {
	fallback := -1
	j := start + 1
scan:
	for j < len(text) {
		c := text[j]
		switch {
		case backslash && c == '\\':
			if j+1 >= len(text) {
				break scan
			}
			_, size := utf8.DecodeRuneInString(text[j+1:])
			j += 1 + size
		case c == quote:
			run := 1
			for j+run < len(text) && text[j+run] == quote {
				run++
			}
			if run%2 == 1 {
				return j + run, true
			}
			fallback = j + run - 1
			j += run
		default:
			j++
		}
	}
	if fallback >= 0 {
		return fallback, true
	}
	return 0, false
}

// matchSQLDollarString recognizes PostgreSQL dollar quoting: $$...$$ or
// $tag$...$tag$.
func matchSQLDollarString(text string, i int) (int, bool) {
	j := i + 1
	if j < len(text) && isSQLIdentStart(text[j]) {
		j++
		for j < len(text) && isSQLIdentChar(text[j]) {
			j++
		}
	}
	if j >= len(text) || text[j] != '$' {
		return 0, false
	}
	delimiter := asciiLower(text[i : j+1])
	rest := asciiLower(text[j+1:])
	end := strings.Index(rest, delimiter)
	if end < 0 {
		return 0, false
	}
	return j + 1 + end + len(delimiter), true
}

func replaceSQLHexNumbers(text string) string {
	if !strings.Contains(text, "0x") && !strings.Contains(text, "0X") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		if text[i] == '0' && i+2 < len(text) && (text[i+1]|0x20) == 'x' && sqlBoundaryBefore(text, i) {
			j := i + 2
			for j < len(text) && isSQLHexDigit(text[j]) {
				j++
			}
			if j > i+2 && sqlBoundaryAfter(text, j) {
				b.WriteString(sqlPlaceholder)
				i = j
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func replaceSQLNumbers(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		c := text[i]
		if isSQLDigit(c) && !sqlNameCharBefore(text, i) {
			if end, ok := matchSQLNumber(text, i); ok {
				b.WriteString(sqlPlaceholder)
				i = end
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// matchSQLNumber matches digits, an optional fraction and an optional
// exponent, and requires a word boundary after the number. Shorter readings
// are tried when the longest one runs into a name ("1.5e" reads as "1").
func matchSQLNumber(text string, i int) (int, bool) {
	intEnd := i
	for intEnd < len(text) && isSQLDigit(text[intEnd]) {
		intEnd++
	}

	fracEnd := -1
	if intEnd+1 < len(text) && text[intEnd] == '.' && isSQLDigit(text[intEnd+1]) {
		fracEnd = intEnd + 1
		for fracEnd < len(text) && isSQLDigit(text[fracEnd]) {
			fracEnd++
		}
	}

	candidates := make([]int, 0, 3)
	if fracEnd >= 0 {
		if expEnd := sqlExponentEnd(text, fracEnd); expEnd >= 0 {
			candidates = append(candidates, expEnd)
		}
		candidates = append(candidates, fracEnd)
	} else if expEnd := sqlExponentEnd(text, intEnd); expEnd >= 0 {
		candidates = append(candidates, expEnd)
	}
	candidates = append(candidates, intEnd)

	for _, end := range candidates {
		if sqlBoundaryAfter(text, end) {
			return end, true
		}
	}
	return 0, false
}

func sqlExponentEnd(text string, i int) int {
	if i >= len(text) || (text[i]|0x20) != 'e' {
		return -1
	}
	j := i + 1
	if j < len(text) && (text[j] == '+' || text[j] == '-') {
		j++
	}
	start := j
	for j < len(text) && isSQLDigit(text[j]) {
		j++
	}
	if j == start {
		return -1
	}
	return j
}

// asciiLower lowercases A-Z only, so byte offsets stay the same.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c | 0x20
		}
	}
	return string(b)
}

func sqlLineEnd(text string, i int) int {
	if end := strings.IndexByte(text[i:], '\n'); end >= 0 {
		return i + end
	}
	return len(text)
}

func isSQLDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isSQLHexDigit(c byte) bool   { return isSQLDigit(c) || ((c|0x20) >= 'a' && (c|0x20) <= 'f') }
func isSQLIdentStart(c byte) bool { return c == '_' || ((c|0x20) >= 'a' && (c|0x20) <= 'z') }
func isSQLIdentChar(c byte) bool  { return isSQLIdentStart(c) || isSQLDigit(c) }
func isSQLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isSQLWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// sqlNameCharBefore keeps digits that belong to a name ("orders2", "t0") or
// a bind marker ("$1", "@p1") untouched.
func sqlNameCharBefore(text string, i int) bool {
	if i == 0 {
		return false
	}
	c := text[i-1]
	return isSQLIdentChar(c) || c == '$'
}

func sqlBoundaryBefore(text string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return !isSQLWordRune(r)
}

func sqlBoundaryAfter(text string, i int) bool {
	if i >= len(text) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[i:])
	return !isSQLWordRune(r)
}
