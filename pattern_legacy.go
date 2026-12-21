//go:build !go1.23

package salopulse

import "net/http"

// Before Go 1.23 the request does not carry the pattern that matched it.
func requestPattern(*http.Request) string {
	return ""
}
