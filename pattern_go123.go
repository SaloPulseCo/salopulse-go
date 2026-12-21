//go:build go1.23

package salopulse

import "net/http"

// requestPattern returns the ServeMux pattern that matched the request
// ("GET /orders/{id}"), available since Go 1.23.
func requestPattern(r *http.Request) string {
	return r.Pattern
}
