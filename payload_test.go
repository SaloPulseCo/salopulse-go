package salopulse

import (
	"context"
	"encoding/json"
	"testing"
)

// newTestClient returns an initialized client wired to a dummy DSN with the
// flusher running but no real network use in these unit tests.
func newTestClient(t *testing.T) *Client {
	t.Helper()
	c := &Client{}
	if err := c.Init(Config{
		DSN:           "https://testkey@ingest.example.com",
		Release:       "v1.0.0",
		Service:       "test-svc",
		SampleRate:    1.0,
		SampleRateSet: true,
	}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func marshalEvent(t *testing.T, e *Event) map[string]any {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

func TestEnvelopeShape(t *testing.T) {
	c := newTestClient(t)
	e := c.buildEvent("error", map[string]any{"message": "x"}, "req-1", nil)
	m := marshalEvent(t, e)

	for _, k := range []string{"type", "data", "envelope"} {
		if _, ok := m[k]; !ok {
			t.Errorf("top-level key %q missing", k)
		}
	}
	if m["type"] != "error" {
		t.Errorf("type = %v", m["type"])
	}

	env, ok := m["envelope"].(map[string]any)
	if !ok {
		t.Fatalf("envelope not an object: %T", m["envelope"])
	}
	if env["request_id"] != "req-1" {
		t.Errorf("request_id = %v", env["request_id"])
	}
	if env["release"] != "v1.0.0" {
		t.Errorf("release = %v", env["release"])
	}
	if env["service"] != "test-svc" {
		t.Errorf("service = %v", env["service"])
	}
	if _, ok := env["timestamp"]; !ok {
		t.Error("timestamp missing")
	}
	sdk, ok := env["sdk"].(map[string]any)
	if !ok {
		t.Fatalf("sdk not an object: %T", env["sdk"])
	}
	if sdk["version"] != Version {
		t.Errorf("sdk.version = %v, want %v", sdk["version"], Version)
	}
	if sdk["platform"] != "go" {
		t.Errorf("sdk.platform = %v, want go", sdk["platform"])
	}
}

func TestEnvelopeCompactsNilRequestID(t *testing.T) {
	c := newTestClient(t)
	e := c.buildEvent("deploy", map[string]any{"release": "v1.0.0"}, "", nil)
	m := marshalEvent(t, e)
	env := m["envelope"].(map[string]any)
	if _, ok := env["request_id"]; ok {
		t.Error("request_id should be omitted when empty")
	}
}

func TestSQLEventShape(t *testing.T) {
	c := newTestClient(t)
	SetDatabaseDialect("postgres")
	t.Cleanup(func() { SetDatabaseDialect("") })

	rc := NewRequestContext("/users", "GET")
	ctx := WithRequestContext(context.Background(), rc)
	c.CaptureSQL(ctx, "SELECT * FROM users WHERE id = 1", 5, 1)

	events := rc.drainSQLForFlush(c.n1Threshold)
	if len(events) != 1 {
		t.Fatalf("expected 1 sql event, got %d", len(events))
	}
	m := marshalEvent(t, events[0])
	if m["type"] != "sql" {
		t.Errorf("type = %v", m["type"])
	}
	data := m["data"].(map[string]any)
	for _, k := range []string{"query", "duration_ms", "endpoint", "http_method", "rows_returned", "n1_detected", "sequence"} {
		if _, ok := data[k]; !ok {
			t.Errorf("sql data key %q missing", k)
		}
	}
	env := m["envelope"].(map[string]any)
	if env["database_dialect"] != "postgres" {
		t.Errorf("database_dialect = %v", env["database_dialect"])
	}
	if data["n1_detected"] != false {
		t.Errorf("n1_detected = %v, want false", data["n1_detected"])
	}
	if data["sequence"].(float64) != 1 {
		t.Errorf("sequence = %v, want 1", data["sequence"])
	}
}

func TestErrorEventShape(t *testing.T) {
	c := newTestClient(t)
	rc := NewRequestContext("/x", "POST")
	ctx := WithRequestContext(context.Background(), rc)

	var captured *Event
	c.cfg.BeforeSend = func(e *Event) *Event {
		if e.Type == "error" {
			captured = e
		}
		return nil // drop so we don't actually buffer/send
	}
	c.CaptureException(ctx, errForTest("boom"))

	if captured == nil {
		t.Fatal("error event not produced")
	}
	m := marshalEvent(t, captured)
	data := m["data"].(map[string]any)
	for _, k := range []string{"error_class", "message", "stack_trace", "stack_frames", "endpoint", "http_method", "level"} {
		if _, ok := data[k]; !ok {
			t.Errorf("error data key %q missing", k)
		}
	}
	if data["message"] != "boom" {
		t.Errorf("message = %v", data["message"])
	}
	frames, ok := data["stack_frames"].([]any)
	if !ok || len(frames) == 0 {
		t.Fatalf("stack_frames missing/empty")
	}
	f0 := frames[0].(map[string]any)
	for _, k := range []string{"filename", "lineno", "function", "abs_path", "in_app"} {
		if _, ok := f0[k]; !ok {
			t.Errorf("stack frame key %q missing", k)
		}
	}
}

type errForTest string

func (e errForTest) Error() string { return string(e) }
