package salopulse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type notFoundError struct{ id int }

func (e *notFoundError) Error() string { return "order " + strconv.Itoa(e.id) + " not found" }

func requestCtx(endpoint string) (context.Context, *RequestContext) {
	rc := NewRequestContext(endpoint, "GET")
	return WithRequestContext(context.Background(), rc), rc
}

func TestErrorEventMatchesTheContractTheAPIReads(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{Release: "v9", Service: "shop", Environment: "staging"})
	ctx, rc := requestCtx("/orders")
	rc.SetUser(map[string]any{"id": 7, "password": "p", "apiKey": "k"})

	c.CaptureException(ctx, errors.New("boom 42"))
	c.Flush()

	events := ingest.byType("error")
	if len(events) != 1 {
		t.Fatalf("error events = %d, want 1", len(events))
	}
	data := eventData(events[0])

	if _, has := data["level"]; has {
		t.Errorf("exceptions must not carry a level (the Ruby SDK sends none): %v", data["level"])
	}
	if data["error_class"] != "errors.errorString" || data["message"] != "boom 42" {
		t.Errorf("class/message = %v / %v", data["error_class"], data["message"])
	}
	if data["endpoint"] != "/orders" || data["http_method"] != "GET" {
		t.Errorf("endpoint/method = %v / %v", data["endpoint"], data["http_method"])
	}
	user := data["user_context"].(map[string]any)
	if user["password"] != filtered || user["apiKey"] != filtered || user["id"] != float64(7) {
		t.Errorf("user_context = %v", user)
	}

	frames := data["stack_frames"].([]any)
	if len(frames) == 0 || len(frames) > maxFrames {
		t.Fatalf("stack_frames = %d", len(frames))
	}
	first := frames[0].(map[string]any)
	// Keys the API and dashboard read; the Ruby SDK's names.
	for _, key := range []string{"file", "abs_path", "line", "method", "in_app"} {
		if _, ok := first[key]; !ok {
			t.Errorf("stack frame key %q missing: %v", key, first)
		}
	}
	for _, key := range []string{"filename", "lineno", "function"} {
		if _, ok := first[key]; ok {
			t.Errorf("stack frame still carries the old key %q", key)
		}
	}
	// Newest frame first, and it is the caller, not the SDK.
	method, _ := first["method"].(string)
	if !strings.HasSuffix(method, "TestErrorEventMatchesTheContractTheAPIReads") {
		t.Errorf("first frame = %q, want this test function", method)
	}
	for _, f := range frames {
		m, _ := f.(map[string]any)["method"].(string)
		if strings.Contains(m, "CaptureException") || strings.Contains(m, "frameClassifier") {
			t.Errorf("SDK frame in the stack: %q", m)
		}
	}

	// "file:line:in 'method'": the API takes the first line, strips the
	// line number with /:\d+(:in\b|$)/ and groups errors by what is left.
	trace, _ := data["stack_trace"].(string)
	firstLine := strings.SplitN(trace, "\n", 2)[0]
	want := regexp.MustCompile(`^.+capture_test\.go:\d+:in '.*TestErrorEventMatchesTheContractTheAPIReads'$`)
	if !want.MatchString(firstLine) {
		t.Errorf("stack_trace first line = %q", firstLine)
	}

	env := eventEnvelope(events[0])
	if env["release"] != "v9" || env["service"] != "shop" || env["environment"] != "staging" {
		t.Errorf("envelope = %v", env)
	}
	if env["source"] != "http" || env["request_id"] != rc.RequestID {
		t.Errorf("envelope request fields = %v", env)
	}
	sdk := env["sdk"].(map[string]any)
	if sdk["platform"] != "go" || sdk["version"] != Version {
		t.Errorf("sdk = %v", sdk)
	}
}

func TestErrorClassLooksThroughPlainWrappers(t *testing.T) {
	custom := &notFoundError{id: 3}
	cases := []struct {
		err  error
		want string
	}{
		{errors.New("x"), "errors.errorString"},
		{custom, sdkPackage + ".notFoundError"},
		{fmt.Errorf("loading: %w", custom), sdkPackage + ".notFoundError"},
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", custom)), sdkPackage + ".notFoundError"},
		{fmt.Errorf("two: %w and %w", custom, io.EOF), sdkPackage + ".notFoundError"},
		{errors.Join(custom, io.EOF), sdkPackage + ".notFoundError"},
		{fmt.Errorf("read: %w", io.EOF), "errors.errorString"},
		{panicToError("kaboom"), "panic"},
	}
	for _, c := range cases {
		if got := errorClass(c.err); got != c.want {
			t.Errorf("errorClass(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestIgnoredErrorsAreNotReported(t *testing.T) {
	sentinel := errors.New("client went away")
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{
		IgnoredErrors:        []error{sentinel, nil},
		IgnoredErrorClasses:  []string{sdkPackage + ".notFoundError"},
		IgnoredErrorPatterns: []*regexp.Regexp{regexp.MustCompile(`\.netOpError$`), nil},
	})
	ctx := context.Background()

	c.CaptureException(ctx, sentinel)
	c.CaptureException(ctx, fmt.Errorf("writing response: %w", sentinel))
	c.CaptureException(ctx, &notFoundError{id: 1})
	c.CaptureException(ctx, fmt.Errorf("handler: %w", &notFoundError{id: 2}))
	c.CaptureException(ctx, &netOpError{})
	c.CaptureException(ctx, http.ErrAbortHandler)
	c.CaptureException(ctx, nil)
	c.CaptureException(ctx, errors.New("a real failure"))
	c.Flush()

	events := ingest.byType("error")
	if len(events) != 1 || eventData(events[0])["message"] != "a real failure" {
		t.Errorf("reported errors = %v", events)
	}
}

func TestSamplingIsDecidedOncePerRequest(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{SampleRate: 0.5, SampleRateSet: true, N1Threshold: 5})

	kept, dropped := 0, 0
	for i := 0; i < 200; i++ {
		ctx, rc := requestCtx("/n1")
		for q := 0; q < 12; q++ {
			c.CaptureSQL(ctx, fmt.Sprintf("SELECT * FROM t WHERE id = %d", q), 1, 1)
		}
		events := rc.finishSQL(5)
		switch len(events) {
		case 12:
			kept++
			for _, e := range events {
				if e.Data["n1_detected"] != true {
					t.Fatalf("request %d: a sampled request lost its N+1 flag", i)
				}
			}
		case 0:
			dropped++
		default:
			t.Fatalf("request %d kept %d of 12 queries: sampling split the request", i, len(events))
		}
	}
	if kept == 0 || dropped == 0 {
		t.Errorf("kept=%d dropped=%d: expected a mix at sample rate 0.5", kept, dropped)
	}
}

func TestSQLIsObfuscatedAndCappedByDefault(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	ctx := context.Background()

	c.captureSQL(ctx, "SELECT * FROM users WHERE email = 'a@b.com' AND age > 30", 2, 1, "postgres")
	c.CaptureSQL(ctx, "SELECT '"+strings.Repeat("x", 20000)+"' , "+strings.Repeat("col, ", 4000)+"1", 1, -1)
	c.Flush()

	events := ingest.byType("sql")
	if len(events) != 2 {
		t.Fatalf("sql events = %d, want 2", len(events))
	}
	first := eventData(events[0])
	if first["query"] != "SELECT * FROM users WHERE email = ? AND age > ?" {
		t.Errorf("query = %q", first["query"])
	}
	if first["rows_returned"] != float64(1) || first["duration_ms"] != float64(2) || first["n1_detected"] != false {
		t.Errorf("sql data = %v", first)
	}
	if eventEnvelope(events[0])["database_dialect"] != "postgres" {
		t.Errorf("dialect = %v", eventEnvelope(events[0])["database_dialect"])
	}
	second := eventData(events[1])
	query := second["query"].(string)
	if len(query) != maxTextBytes || !strings.HasSuffix(query, truncationMark) || strings.Contains(query, "xxxx") {
		t.Errorf("long query: len=%d", len(query))
	}
	if _, has := second["rows_returned"]; has {
		t.Errorf("unknown row count must be left out: %v", second["rows_returned"])
	}
}

func TestSQLObfuscationCanBeSwitchedOff(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{DisableSQLObfuscation: true})
	c.CaptureSQL(context.Background(), "SELECT * FROM users WHERE id = 1", 1, 1)
	c.Flush()
	if got := eventData(ingest.byType("sql")[0])["query"]; got != "SELECT * FROM users WHERE id = 1" {
		t.Errorf("query = %q", got)
	}
}

func TestN1DetectionAndSequence(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{N1Threshold: 3})
	ctx, rc := requestCtx("/n1")

	for i := 0; i < 3; i++ {
		c.CaptureSQL(ctx, fmt.Sprintf("SELECT * FROM posts WHERE user_id = %d", i), 2, 1)
	}
	c.CaptureSQL(ctx, "SELECT * FROM accounts WHERE id = 9", 1, 1)
	c.rt.Load().flushRequestScopeEvents(rc)
	c.Flush()

	events := ingest.byType("sql")
	if len(events) != 4 {
		t.Fatalf("sql events = %d, want 4", len(events))
	}
	flagged := 0
	for i, e := range events {
		data := eventData(e)
		if data["n1_detected"] == true {
			flagged++
		}
		if data["sequence"] != float64(i+1) {
			t.Errorf("event %d sequence = %v", i, data["sequence"])
		}
		if eventEnvelope(e)["request_id"] != rc.RequestID {
			t.Errorf("event %d is not tied to the request", i)
		}
	}
	if flagged != 3 {
		t.Errorf("flagged = %d, want 3", flagged)
	}
}

// A request running tens of thousands of queries must not keep them all.
func TestSQLPerRequestIsCappedButStillCounted(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{MaxBufferSize: 5000})
	rt := c.rt.Load()
	ctx, rc := requestCtx("/export")

	const total = maxSQLEvents + 500
	for i := 0; i < total; i++ {
		c.CaptureSQL(ctx, fmt.Sprintf("SELECT * FROM rows WHERE id = %d", i), 0, 1)
	}
	if got := rc.sqlCount(); got != total {
		t.Errorf("counted = %d, want %d", got, total)
	}
	rc.mu.Lock()
	stored, repeats := len(rc.sqlEvents), rc.fingerprintCounts["select * from rows where id = ?"]
	rc.mu.Unlock()
	if stored != maxSQLEvents {
		t.Errorf("stored = %d, want %d", stored, maxSQLEvents)
	}
	if repeats != total {
		t.Errorf("fingerprint count = %d, want %d", repeats, total)
	}

	rt.capturePerformance(rc, 200, "", nil)
	rt.flushRequestScopeEvents(rc)
	c.Flush()
	if got := eventData(ingest.byType("performance")[0])["span_count"]; got != float64(total+1) {
		t.Errorf("span_count = %v, want %d", got, total+1)
	}
	sql := ingest.byType("sql")
	if len(sql) != maxSQLEvents || eventData(sql[0])["n1_detected"] != true {
		t.Errorf("sent sql events = %d, first flagged = %v", len(sql), eventData(sql[0])["n1_detected"])
	}
}

// A goroutine that outlives its request used to lose its queries.
func TestSQLAfterTheRequestEndedIsStillSent(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	ctx, rc := requestCtx("/bg")

	c.CaptureSQL(ctx, "SELECT 1", 1, 1)
	c.rt.Load().flushRequestScopeEvents(rc)
	c.CaptureSQL(ctx, "SELECT 2 /* late */", 1, 1)
	c.Flush()

	events := ingest.byType("sql")
	if len(events) != 2 {
		t.Fatalf("sql events = %d, want 2", len(events))
	}
	late := events[1]
	if eventEnvelope(late)["request_id"] != rc.RequestID {
		t.Errorf("late query lost its request id: %v", eventEnvelope(late))
	}
}

func TestCaptureMessageKeepsItsLevel(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	c.CaptureMessage(context.Background(), "cache miss", "warning")
	c.CaptureMessage(context.Background(), "hello", "")
	c.Flush()
	events := ingest.byType("error")
	if len(events) != 2 {
		t.Fatalf("events = %d", len(events))
	}
	if eventData(events[0])["level"] != "warning" || eventData(events[1])["level"] != "info" {
		t.Errorf("levels = %v, %v", eventData(events[0])["level"], eventData(events[1])["level"])
	}
	if eventData(events[0])["error_class"] != "Salopulse::Message" {
		t.Errorf("error_class = %v", eventData(events[0])["error_class"])
	}
}

func TestTagsSourceAndParentTravelInTheEnvelope(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})

	rc := NewRequestContext("ReportJob", "JOB")
	rc.Source = "job"
	rc.ParentRequestID = "parent-123"
	ctx := WithRequestContext(context.Background(), rc)
	useDefault(t, c)
	SetTag(ctx, "plan", "pro")
	SetTag(ctx, "auth_token", "must not leave")

	c.CaptureMessage(ctx, "with context", "info")
	c.CaptureMessage(context.Background(), "without context", "info")
	c.Flush()

	events := ingest.byType("error")
	with, without := eventEnvelope(events[0]), eventEnvelope(events[1])
	tags, _ := with["tags"].(map[string]any)
	if with["source"] != "job" || with["parent_request_id"] != "parent-123" || tags["plan"] != "pro" || tags["auth_token"] != filtered {
		t.Errorf("envelope = %v", with)
	}
	for _, key := range []string{"source", "parent_request_id", "tags", "request_id"} {
		if _, has := without[key]; has {
			t.Errorf("event without a request carries %q", key)
		}
	}
}

type netOpError struct{}

func (*netOpError) Error() string { return "write: broken pipe" }
