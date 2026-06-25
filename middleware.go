package salopulse

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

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
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(b)
}

func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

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

			func() {
				defer func() { _ = recover() }()
				ip := clientIP(r)
				headers := ScrubHeaders(flattenHeaders(r))
				c.capturePerformance(rc, rw.status, ip, headers, nil)
				c.flushRequestScopeEvents(rc)
			}()

			if rec != nil {
				panic(rec)
			}
		}()

		next.ServeHTTP(rw, r)
	})
}

func deriveEndpoint(r *http.Request) string {
	if r.URL == nil {
		return ""
	}
	return r.URL.Path
}

func clientIP(r *http.Request) string {
	if r.RemoteAddr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func flattenHeaders(r *http.Request) map[string]string {
	out := make(map[string]string, len(r.Header))
	for k, v := range r.Header {
		out[k] = strings.Join(v, ", ")
	}
	return out
}

type panicError struct{ msg string }

func (e *panicError) Error() string { return e.msg }

func panicToError(rec any) error {
	if err, ok := rec.(error); ok {
		return err
	}
	return &panicError{msg: fmt.Sprint(rec)}
}
