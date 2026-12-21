package salopulse

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Nothing in this test suite talks to a real network: clients are built with
// fakeIngest as their HTTP transport.

type memLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *memLogger) Warn(msg string)  { l.add("WARN " + msg) }
func (l *memLogger) Error(msg string) { l.add("ERROR " + msg) }

func (l *memLogger) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

func (l *memLogger) count(fragment string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, fragment) {
			n++
		}
	}
	return n
}

func (l *memLogger) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type fakeResponse struct {
	code   int
	header http.Header
}

// fakeIngest stands in for the Salopulse API as an http.RoundTripper.
type fakeIngest struct {
	mu       sync.Mutex
	events   []map[string]any
	requests []*http.Request
	batches  []int
	// respond chooses the answer for the n-th request (starting at 1);
	// nil answers 202 to everything.
	respond func(n int) fakeResponse
	// hang makes every request wait until its context is cancelled.
	hang bool
}

func (f *fakeIngest) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.hang {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}

	body, _ := io.ReadAll(req.Body)
	var payload struct {
		Events []map[string]any `json:"events"`
	}
	decodeErr := json.Unmarshal(body, &payload)

	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	respond := f.respond
	f.mu.Unlock()

	resp := fakeResponse{code: http.StatusAccepted}
	if respond != nil {
		resp = respond(n)
	}
	if decodeErr != nil {
		resp = fakeResponse{code: http.StatusBadRequest}
	}
	if resp.code >= 200 && resp.code < 300 {
		f.mu.Lock()
		f.events = append(f.events, payload.Events...)
		f.batches = append(f.batches, len(payload.Events))
		f.mu.Unlock()
	}
	if resp.header == nil {
		resp.header = http.Header{}
	}
	return &http.Response{
		StatusCode: resp.code,
		Header:     resp.header,
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Request:    req,
	}, nil
}

func (f *fakeIngest) httpClient() *http.Client { return &http.Client{Transport: f} }

func (f *fakeIngest) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeIngest) accepted() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.events...)
}

func (f *fakeIngest) byType(eventType string) []map[string]any {
	var out []map[string]any
	for _, e := range f.accepted() {
		if e["type"] == eventType {
			out = append(out, e)
		}
	}
	return out
}

func eventData(e map[string]any) map[string]any {
	data, _ := e["data"].(map[string]any)
	return data
}

func eventEnvelope(e map[string]any) map[string]any {
	env, _ := e["envelope"].(map[string]any)
	return env
}

func testTransport(ingest *fakeIngest) *Transport {
	dsn := &DSN{APIKey: "k", Host: "ingest.invalid", Scheme: "https", IngestURL: "https://ingest.invalid/api/v1/ingest"}
	tr := newTransport(dsn, Version, &memLogger{}, ingest.httpClient())
	tr.sleep = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }
	return tr
}

func testEvents(n int) []*Event {
	out := make([]*Event, n)
	for i := range out {
		out[i] = &Event{Type: "error", Data: map[string]any{"message": "m", "i": i}, Envelope: Envelope{}}
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
