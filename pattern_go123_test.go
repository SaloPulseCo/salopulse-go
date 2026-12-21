//go:build go1.23

//go:debug httpmuxgo121=0

package salopulse

// This module declares go 1.21, which makes its test binary default to the
// pre-1.22 ServeMux. Applications on go 1.22 or later get the new one; the
// go:debug line above asks for it here so the pattern handling is exercised.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// "/orders/123" and "/orders/124" used to be two endpoints.
func TestMiddlewareUsesTheRoutePattern(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		CaptureSQL(r.Context(), "SELECT 1", 1, 1)
		CaptureMessage(r.Context(), "inside", "info")
	})
	mux.HandleFunc("/static/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/static/app.css" {
			http.NotFound(w, r)
		}
	})
	handler := Middleware(mux)

	for _, path := range []string{"/orders/123", "/orders/124", "/static/app.css", "/static/wp-login.php", "/no/such/route"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	c.Flush()

	var endpoints []string
	for _, e := range ingest.byType("performance") {
		endpoints = append(endpoints, eventData(e)["endpoint"].(string))
	}
	want := []string{
		"/orders/{id}", "/orders/{id}",
		"/static/",             // a prefix route that served the file
		"/static/wp-login.php", // the same route answering 404: raw path, for scanner detection
		"/no/such/route",       // nothing matched: raw path
	}
	if len(endpoints) != len(want) {
		t.Fatalf("endpoints = %v", endpoints)
	}
	for i := range want {
		if endpoints[i] != want[i] {
			t.Errorf("endpoint %d = %q, want %q", i, endpoints[i], want[i])
		}
	}
	for _, kind := range []string{"sql", "error"} {
		if got := len(ingest.byType(kind)); got != 2 {
			t.Fatalf("%s events = %d, want 2 (was the handler reached?)", kind, got)
		}
		for _, e := range ingest.byType(kind) {
			if got := eventData(e)["endpoint"]; got != "/orders/{id}" {
				t.Errorf("%s endpoint = %v", kind, got)
			}
		}
	}
}

func TestRoutePatternStripsMethodAndHost(t *testing.T) {
	cases := map[string]string{
		"":                         "",
		"/orders/{id}":             "/orders/{id}",
		"GET /orders/{id}":         "/orders/{id}",
		"example.com/orders/{id}":  "/orders/{id}",
		"POST example.com/orders/": "/orders/",
		"GET /":                    "/",
	}
	for pattern, want := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.Pattern = pattern
		if got := routePattern(r); got != want {
			t.Errorf("routePattern(%q) = %q, want %q", pattern, got, want)
		}
	}
}
