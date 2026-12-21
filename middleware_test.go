package salopulse

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newMiddlewareClient(t *testing.T, cfg Config) (*fakeIngest, *Client, *memLogger) {
	t.Helper()
	ingest := &fakeIngest{}
	c, logger := newTestClient(t, ingest, cfg)
	useDefault(t, c)
	return ingest, c, logger
}

// spyWriter is a bare ResponseWriter that records what was written to it.
type spyWriter struct {
	header       http.Header
	headerWrites []int
	body         strings.Builder
}

func (w *spyWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *spyWriter) WriteHeader(code int)        { w.headerWrites = append(w.headerWrites, code) }
func (w *spyWriter) Write(b []byte) (int, error) { return w.body.Write(b) }

func serve(handler http.Handler, method, target string) *spyWriter {
	w := &spyWriter{}
	handler.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

// The wrapper used to hide http.Hijacker, which breaks WebSocket upgrades,
// and gave http.ResponseController nothing to unwrap.
func TestMiddlewareKeepsWhatTheRealWriterOffers(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})

	var hijacker, pusher, flusher, readerFrom bool
	var deadlineErr, hijackErr error
	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pusher = w.(http.Pusher)
		_, flusher = w.(http.Flusher)
		_, readerFrom = w.(io.ReaderFrom)
		deadlineErr = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))

		var hj http.Hijacker
		if hj, hijacker = w.(http.Hijacker); hijacker {
			var conn net.Conn
			var buf *bufio.ReadWriter
			if conn, buf, hijackErr = hj.Hijack(); hijackErr == nil {
				_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: close\r\n\r\n")
				_ = buf.Flush()
				_ = conn.Close()
			}
		}
	}))
	srv := httptest.NewServer(handler) // loopback only; HTTP/1.1 writers can be hijacked
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	if !hijacker || hijackErr != nil {
		t.Errorf("Hijacker visible=%v, Hijack error=%v", hijacker, hijackErr)
	}
	if pusher {
		t.Error("an HTTP/1.1 writer cannot push; the wrapper must not claim it can")
	}
	if !flusher || !readerFrom {
		t.Errorf("Flusher=%v ReaderFrom=%v", flusher, readerFrom)
	}
	if deadlineErr != nil {
		t.Errorf("ResponseController through the wrapper: %v", deadlineErr)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Errorf("client saw status %d", resp.StatusCode)
	}

	// The client has its answer before the server-side handler returns.
	waitFor(t, "the performance event", func() bool {
		c.Flush()
		return len(ingest.byType("performance")) == 1
	})
	if got := eventData(ingest.byType("performance")[0])["status_code"]; got != float64(http.StatusSwitchingProtocols) {
		t.Errorf("recorded status = %v", got)
	}
}

func TestMiddlewareDoesNotInventInterfaces(t *testing.T) {
	newMiddlewareClient(t, Config{})
	var hijacker, pusher bool
	serve(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hijacker = w.(http.Hijacker)
		_, pusher = w.(http.Pusher)
		// Works on a writer without ReaderFrom too.
		_, _ = io.Copy(w, strings.NewReader("copied"))
	})), "GET", "/plain")
	if hijacker || pusher {
		t.Errorf("wrapper claims Hijacker=%v Pusher=%v on a writer that has neither", hijacker, pusher)
	}
}

func TestMiddlewareRecordsRequest(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{N1Threshold: 2})

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetUser(r.Context(), map[string]any{"id": 1})
		CaptureSQL(r.Context(), "SELECT * FROM a WHERE id = 1", 1, 1)
		CaptureSQL(r.Context(), "SELECT * FROM a WHERE id = 2", 1, 1)
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))
	req := httptest.NewRequest("POST", "/orders/123?token=abc", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Csrf-Token", "csrf")
	req.Header.Set("Accept", "text/plain")
	req.RemoteAddr = "203.0.113.9:4711"
	w := &spyWriter{}
	handler.ServeHTTP(w, req)
	c.Flush()

	if len(w.headerWrites) != 2 || w.body.String() != "ok" {
		t.Errorf("response changed: headers=%v body=%q", w.headerWrites, w.body.String())
	}

	perf := ingest.byType("performance")
	if len(perf) != 1 {
		t.Fatalf("performance events = %d", len(perf))
	}
	data := eventData(perf[0])
	if data["status_code"] != float64(201) || data["http_method"] != "POST" || data["endpoint"] != "/orders/123" {
		t.Errorf("performance = %v", data)
	}
	if data["span_count"] != float64(3) || data["ip"] != "203.0.113.9" {
		t.Errorf("span_count/ip = %v / %v", data["span_count"], data["ip"])
	}
	headers := data["request_headers"].(map[string]any)
	if headers["Authorization"] != filtered || headers["X-Csrf-Token"] != filtered || headers["Accept"] != "text/plain" {
		t.Errorf("request_headers = %v", headers)
	}
	if _, has := data["request_params"]; has {
		t.Error("the Go SDK does not send request params")
	}

	sql := ingest.byType("sql")
	if len(sql) != 2 {
		t.Fatalf("sql events = %d", len(sql))
	}
	for _, e := range sql {
		if eventData(e)["n1_detected"] != true || eventEnvelope(e)["request_id"] != eventEnvelope(perf[0])["request_id"] {
			t.Errorf("sql event = %v", e)
		}
	}
}

func TestMiddlewareTruncatesOversizedHeaders(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	req := httptest.NewRequest("GET", "/", nil)
	for i := 0; i < 20; i++ {
		req.Header.Set("X-Big-"+strings.Repeat("a", i+1), strings.Repeat("v", 900))
	}
	Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(&spyWriter{}, req)
	c.Flush()
	headers := eventData(ingest.byType("performance")[0])["request_headers"].(map[string]any)
	if len(headers) != 1 || headers["_truncated"] != true {
		t.Errorf("request_headers = %v", headers)
	}
}

// The middleware used to answer 500 itself before passing the panic on,
// which took the response away from the application's own recovery.
func TestMiddlewarePassesPanicsOnUntouched(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	boom := errors.New("kaboom")

	w := &spyWriter{}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(boom)
		})).ServeHTTP(w, httptest.NewRequest("GET", "/panic", nil))
	}()
	c.Flush()

	if recovered != any(boom) {
		t.Errorf("recovered %v, want the application's own panic value", recovered)
	}
	if len(w.headerWrites) != 0 || w.body.Len() != 0 {
		t.Errorf("the SDK wrote to the response: headers=%v body=%q", w.headerWrites, w.body.String())
	}

	errs := ingest.byType("error")
	if len(errs) != 1 {
		t.Fatalf("error events = %d, want 1", len(errs))
	}
	data := eventData(errs[0])
	if data["message"] != "kaboom" || data["endpoint"] != "/panic" {
		t.Errorf("error = %v", data)
	}
	first := data["stack_frames"].([]any)[0].(map[string]any)
	method, _ := first["method"].(string)
	if !strings.Contains(method, "TestMiddlewarePassesPanicsOnUntouched") {
		t.Errorf("first frame = %q, want the handler that panicked (not the SDK, not runtime.gopanic)", method)
	}
	env, _ := data["environment_data"].(map[string]any)
	if _, ok := env["headers"]; !ok {
		t.Errorf("environment_data = %v", data["environment_data"])
	}
	if got := eventData(ingest.byType("performance")[0])["status_code"]; got != float64(500) {
		t.Errorf("recorded status = %v, want 500", got)
	}
}

func TestMiddlewareReportsNonErrorPanics(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	func() {
		defer func() { _ = recover() }()
		serve(Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("plain text") })), "GET", "/p")
	}()
	c.Flush()
	data := eventData(ingest.byType("error")[0])
	if data["error_class"] != "panic" || data["message"] != "plain text" {
		t.Errorf("error = %v / %v", data["error_class"], data["message"])
	}
}

// http.ErrAbortHandler is how a handler gives up on purpose.
func TestMiddlewareDoesNotReportAbortHandler(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		serve(Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		})), "GET", "/abort")
	}()
	c.Flush()
	if recovered != any(http.ErrAbortHandler) {
		t.Errorf("recovered %v, want http.ErrAbortHandler", recovered)
	}
	if n := len(ingest.byType("error")); n != 0 {
		t.Errorf("abort reported as %d error(s)", n)
	}
	if n := len(ingest.byType("performance")); n != 0 {
		t.Errorf("an aborted response without a status got %d performance event(s)", n)
	}
}

func TestMiddlewareSurvivesItsOwnFailures(t *testing.T) {
	_, c, logger := newMiddlewareClient(t, Config{BeforeSend: func(*Event) *Event { panic("hook") }})
	w := serve(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		CaptureSQL(r.Context(), "SELECT 1", 1, 1)
		_, _ = w.Write([]byte("fine"))
	})), "GET", "/")
	c.Flush()
	if w.body.String() != "fine" {
		t.Errorf("body = %q", w.body.String())
	}
	if logger.count("before_send failed") != 1 {
		t.Errorf("log:\n%s", logger.all())
	}
}

func TestSetEndpointNamesTheRequest(t *testing.T) {
	ingest, c, _ := newMiddlewareClient(t, Config{})
	serve(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		CaptureSQL(r.Context(), "SELECT 1", 1, 1) // captured before the name is known
		SetEndpoint(r.Context(), "/orders/:id")
	})), "GET", "/orders/123")
	c.Flush()
	if got := eventData(ingest.byType("performance")[0])["endpoint"]; got != "/orders/:id" {
		t.Errorf("performance endpoint = %v", got)
	}
	if got := eventData(ingest.byType("sql")[0])["endpoint"]; got != "/orders/:id" {
		t.Errorf("sql endpoint = %v, want the final name", got)
	}
}

func TestMiddlewarePassesThroughWhenDisabled(t *testing.T) {
	useDefault(t, &Client{})
	w := serve(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if RequestContextFrom(r.Context()) != nil {
			t.Error("a disabled SDK must not touch the request")
		}
		w.WriteHeader(http.StatusTeapot)
	})), "GET", "/")
	if len(w.headerWrites) != 1 || w.headerWrites[0] != http.StatusTeapot {
		t.Errorf("headers = %v", w.headerWrites)
	}
}
