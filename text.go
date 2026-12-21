package salopulse

import (
	"strings"
	"unicode/utf8"
)

const (
	// maxTextBytes matches the API, which stores at most this many bytes per
	// text column (query, error message, stack trace).
	maxTextBytes = 8192
	// maxEndpointBytes bounds the endpoint name; a raw path can be arbitrarily long.
	maxEndpointBytes = 2048
	truncationMark   = "...[truncated]"
)

// cleanText makes an arbitrary string safe to put in an event: valid UTF-8
// and at most maxBytes long.
func cleanText(s string, maxBytes int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	if len(s) <= maxBytes {
		return s
	}

	keep := maxBytes - len(truncationMark)
	if keep < 0 {
		keep = 0
	}
	cut := s[:keep]
	// The cut may have split a multi-byte character; drop the broken tail.
	for len(cut) > 0 {
		r, size := utf8.DecodeLastRuneInString(cut)
		if r != utf8.RuneError || size > 1 {
			break
		}
		cut = cut[:len(cut)-1]
	}
	return cut + truncationMark
}
