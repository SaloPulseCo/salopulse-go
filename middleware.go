package salopulse

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

// responseWriter records the status the handler answered with. It must not
// take anything away from the writer it wraps: Unwrap serves
// http.ResponseController, and wrapResponseWriter keeps Hijacker and Pusher
// visible whenever the real writer has them.
type responseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	hijacked    bool
}

func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *responseWriter) WriteHeader(code int) {
	// 1xx headers (100 Continue, 103 Early Hints) come before the real one.
	if !w.wroteHeader && (code < 100 || code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) markWritten() {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
}

func (w *responseWriter) Write(b []byte) (int, error) {
	w.markWritten()
	return w.ResponseWriter.Write(b)
}

func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		w.markWritten()
		f.Flush()
	}
}

// ReadFrom keeps the sendfile fast path of the real writer; without it
// io.Copy falls back to plain writes, exactly as it would on its own.
func (w *responseWriter) ReadFrom(src io.Reader) (int64, error) {
	w.markWritten()
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
}

func (w *responseWriter) hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := w.ResponseWriter.(http.Hijacker).Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, rw, err
}

func (w *responseWriter) push(target string, opts *http.PushOptions) error {
	return w.ResponseWriter.(http.Pusher).Push(target, opts)
}

// The variants below exist because callers discover Hijacker (WebSocket
// upgrades) and Pusher with a type assertion: the wrapper has to offer
// exactly the ones the real writer offers.

type hijackWriter struct{ *responseWriter }

func (w hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.hijack() }

type pushWriter struct{ *responseWriter }

func (w pushWriter) Push(target string, opts *http.PushOptions) error { return w.push(target, opts) }

type hijackPushWriter struct{ *responseWriter }

func (w hijackPushWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.hijack() }
func (w hijackPushWriter) Push(target string, opts *http.PushOptions) error {
	return w.push(target, opts)
}

func wrapResponseWriter(w http.ResponseWriter) (http.ResponseWriter, *responseWriter) {
	rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}
	_, hijacker := w.(http.Hijacker)
	_, pusher := w.(http.Pusher)
	switch {
	case hijacker && pusher:
		return hijackPushWriter{rw}, rw
	case hijacker:
		return hijackWriter{rw}, rw
	case pusher:
		return pushWriter{rw}, rw
	default:
		return rw, rw
	}
}

// Middleware records one performance event per request, ties the SQL and
// errors captured during the request to it, and reports panics. It never
// changes the response: a panic is passed on exactly as it was raised.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := client().rt.Load()
		if rt == nil {
			next.ServeHTTP(w, r)
			return
		}

		var (
			rc      *RequestContext
			wrapped http.ResponseWriter
			rw      *responseWriter
		)
		started := rt.guard.run("request start", func() {
			rc = NewRequestContext(rawPath(r), r.Method)
			r = r.WithContext(WithRequestContext(r.Context(), rc))
			rc.request = r
			wrapped, rw = wrapResponseWriter(w)
		})
		if !started || rw == nil {
			next.ServeHTTP(w, r)
			return
		}

		defer func() {
			rec := recover()
			rt.guard.run("request finish", func() { rt.finishRequest(r, rc, rw, rec) })
			if rec != nil {
				// The application's own panic, unchanged, for whatever
				// recovery sits above this middleware.
				panic(rec)
			}
		}()

		next.ServeHTTP(wrapped, r)
	})
}

func (rt *runtimeState) finishRequest(r *http.Request, rc *RequestContext, rw *responseWriter, rec any) {
	status := rw.status
	if rw.hijacked && !rw.wroteHeader {
		status = http.StatusSwitchingProtocols
	}

	// http.ErrAbortHandler is how a handler gives up on a response on
	// purpose; net/http itself does not log it.
	aborted := false
	if rec != nil {
		if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			aborted = true
		} else {
			// What the client gets when nothing above recovers. Recorded,
			// never written: the response belongs to the application.
			status = http.StatusInternalServerError
		}
	}

	rc.settleEndpoint(status)

	ip := clientIP(r)
	headers, _ := fit(scrubHeaders(rt.keys, flattenHeaders(r))).(map[string]any)

	if rec != nil && !aborted {
		env := map[string]any{"headers": headers}
		if ip != "" {
			env["ip"] = ip
		}
		rt.captureException(r.Context(), panicToError(rec), env)
	}

	// An aborted response that never got a status has no honest status
	// code to record.
	if !aborted || rw.wroteHeader {
		rt.capturePerformance(rc, status, ip, headers)
	}
	rt.flushRequestScopeEvents(rc)
}

func rawPath(r *http.Request) string {
	if r.URL == nil {
		return ""
	}
	return r.URL.Path
}

// routePattern returns the route template the router matched, without the
// method and host a ServeMux pattern may start with:
// "GET example.com/orders/{id}" -> "/orders/{id}".
func routePattern(r *http.Request) string {
	pattern := requestPattern(r)
	if pattern == "" {
		return ""
	}
	if i := strings.IndexByte(pattern, '/'); i > 0 {
		pattern = pattern[i:]
	} else if i < 0 {
		return ""
	}
	return pattern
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
