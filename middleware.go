package salopulse

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// responseWriter wraps http.ResponseWriter to capture the status code, mirroring
// the Rack middleware's reliance on the response status.
type responseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *responseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		// Implicit 200 on first write without an explicit WriteHeader.
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(b)
}

// Flush implements http.Flusher when the underlying writer supports it.
func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Middleware returns a net/http middleware that opens a request context, emits
// a performance event per request, captures panics as exceptions, and flushes
// request-scope SQL events (with N+1 detection) at request end. It mirrors
// Salopulse::Instrumentation::RackMiddleware.
//
// On panic it captures the exception, responds 500 (if nothing was written),
// and re-panics so upstream recovery/logging still applies.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := client()
		if c.disabled() {
			next.ServeHTTP(w, r)
			return
		}

		endpoint := deriveEndpoint(r)
		rc := NewRequestContext(endpoint, r.Method)
		ctx := WithRequestContext(r.Context(), rc)
		r = r.WithContext(ctx)

		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			rec := recover()
			if rec != nil {
				c.CaptureException(ctx, panicToError(rec))
				if !rw.wroteHeader {
					rw.WriteHeader(http.StatusInternalServerError)
				}
			}

			// Performance event + request-scope flush, guarded so SDK errors
			// never propagate. Mirrors the Rack middleware's ensure block.
			func() {
				defer func() { _ = recover() }()
				ip := clientIP(r)
				headers := ScrubHeaders(flattenHeaders(r))
				c.capturePerformance(rc, rw.status, ip, headers, nil)
				c.flushRequestScopeEvents(rc)
			}()

			if rec != nil {
				panic(rec) // re-panic so upstream handlers/recovery still run
			}
		}()

		next.ServeHTTP(rw, r)
	})
}

// deriveEndpoint returns the route/path used as the event endpoint. net/http
// has no route registry, so the URL path is used (matching the Rack fallback to
// PATH_INFO).
func deriveEndpoint(r *http.Request) string {
	if r.URL == nil {
		return ""
	}
	return r.URL.Path
}

// clientIP extracts the remote client IP (host portion of RemoteAddr).
func clientIP(r *http.Request) string {
	if r.RemoteAddr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// flattenHeaders collapses multi-value headers to a single value, matching the
// scalar header map the sanitizer expects.
func flattenHeaders(r *http.Request) map[string]string {
	out := make(map[string]string, len(r.Header))
	for k, v := range r.Header {
		out[k] = strings.Join(v, ", ")
	}
	return out
}

// panicError wraps a recovered panic value as an error.
type panicError struct{ msg string }

func (e *panicError) Error() string { return e.msg }

func panicToError(rec any) error {
	if err, ok := rec.(error); ok {
		return err
	}
	return &panicError{msg: fmt.Sprint(rec)}
}
