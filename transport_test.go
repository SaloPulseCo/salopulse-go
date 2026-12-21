package salopulse

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestTransportSendsHeadersAndBody(t *testing.T) {
	ingest := &fakeIngest{}
	tr := testTransport(ingest)

	if res := tr.Send(context.Background(), testEvents(2)); res.Status != SendOK {
		t.Fatalf("status = %v, want SendOK", res.Status)
	}
	req := ingest.requests[0]
	if got := req.Header.Get("X-Api-Key"); got != "k" {
		t.Errorf("X-Api-Key = %q", got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := req.Header.Get("User-Agent"); got != "salopulse-go/"+Version {
		t.Errorf("User-Agent = %q", got)
	}
	if got := len(ingest.accepted()); got != 2 {
		t.Errorf("events received = %d, want 2", got)
	}
}

func TestTransportEvery2xxIsSuccess(t *testing.T) {
	for _, code := range []int{200, 201, 202, 204} {
		ingest := &fakeIngest{respond: func(int) fakeResponse { return fakeResponse{code: code} }}
		tr := testTransport(ingest)
		if res := tr.Send(context.Background(), testEvents(1)); res.Status != SendOK {
			t.Errorf("code %d: status = %v, want SendOK", code, res.Status)
		}
		if !tr.SendBatch(testEvents(1)) {
			t.Errorf("code %d: SendBatch = false", code)
		}
	}
}

func TestTransportRetriesServerErrorsThenGivesUp(t *testing.T) {
	ingest := &fakeIngest{respond: func(int) fakeResponse { return fakeResponse{code: 500} }}
	tr := testTransport(ingest)
	if res := tr.Send(context.Background(), testEvents(1)); res.Status != SendFailed {
		t.Errorf("status = %v, want SendFailed", res.Status)
	}
	if got := ingest.requestCount(); got != maxRetries {
		t.Errorf("attempts = %d, want %d", got, maxRetries)
	}
}

func TestTransportDoesNotRetryClientErrors(t *testing.T) {
	for _, code := range []int{400, 401, 404, 422} {
		ingest := &fakeIngest{respond: func(int) fakeResponse { return fakeResponse{code: code} }}
		tr := testTransport(ingest)
		if res := tr.Send(context.Background(), testEvents(1)); res.Status != SendFailed {
			t.Errorf("code %d: status = %v, want SendFailed", code, res.Status)
		}
		if got := ingest.requestCount(); got != 1 {
			t.Errorf("code %d: attempts = %d, want 1", code, got)
		}
	}
}

func TestTransportHandsRateLimitBackWithoutRetrying(t *testing.T) {
	cases := []struct {
		header string
		want   time.Duration
	}{
		{"", defaultRetryAfter},
		{"7", 7 * time.Second},
		{"0", time.Second},
		{"-5", time.Second},
		{"100000", maxRetryAfter},
		{"Wed, 21 Oct 2026 07:28:00 GMT", defaultRetryAfter},
	}
	for _, c := range cases {
		ingest := &fakeIngest{respond: func(int) fakeResponse {
			h := http.Header{}
			if c.header != "" {
				h.Set("Retry-After", c.header)
			}
			return fakeResponse{code: 429, header: h}
		}}
		tr := testTransport(ingest)
		res := tr.Send(context.Background(), testEvents(1))
		if res.Status != SendRateLimited {
			t.Errorf("Retry-After %q: status = %v, want SendRateLimited", c.header, res.Status)
		}
		if res.RetryAfter != c.want {
			t.Errorf("Retry-After %q: wait = %v, want %v", c.header, res.RetryAfter, c.want)
		}
		if got := ingest.requestCount(); got != 1 {
			t.Errorf("Retry-After %q: attempts = %d, want 1 (a 429 must not be retried right away)", c.header, got)
		}
	}
}

func TestTransportSkipsEventsThatCannotBeSerialized(t *testing.T) {
	ingest := &fakeIngest{}
	tr := testTransport(ingest)

	events := testEvents(5)
	events[2].Data["bad"] = math.NaN()
	events[4].Data["worse"] = func() {}

	res := tr.Send(context.Background(), events)
	if res.Status != SendOK || res.Skipped != 2 {
		t.Fatalf("result = %+v, want SendOK with 2 skipped", res)
	}
	if got := len(ingest.accepted()); got != 3 {
		t.Errorf("events received = %d, want 3", got)
	}

	// Nothing serializable at all: no request, nothing to retry.
	before := ingest.requestCount()
	res = tr.Send(context.Background(), []*Event{events[2]})
	if res.Status != SendOK || res.Skipped != 1 || ingest.requestCount() != before {
		t.Errorf("all-bad batch: result = %+v, requests %d -> %d", res, before, ingest.requestCount())
	}
}

func TestTransportReplacesInvalidUTF8(t *testing.T) {
	ingest := &fakeIngest{}
	tr := testTransport(ingest)
	events := testEvents(1)
	events[0].Data["message"] = "bad \xff\xfe bytes"
	if res := tr.Send(context.Background(), events); res.Status != SendOK || res.Skipped != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := len(ingest.accepted()); got != 1 {
		t.Errorf("events received = %d, want 1", got)
	}
}

// An http -> https redirect would turn the POST into a GET; a 200 from the
// page it lands on must not read as "delivered".
func TestTransportDoesNotFollowRedirects(t *testing.T) {
	var landed atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ingest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/landing", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/landing", func(w http.ResponseWriter, r *http.Request) {
		landed.Add(1)
		_, _ = w.Write([]byte("<html>ok</html>"))
	})
	srv := httptest.NewServer(mux) // loopback only
	defer srv.Close()

	dsn := &DSN{APIKey: "k", IngestURL: srv.URL + "/api/v1/ingest"}
	tr := newTransport(dsn, Version, &memLogger{}, srv.Client())
	tr.sleep = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }

	if res := tr.Send(context.Background(), testEvents(1)); res.Status != SendFailed {
		t.Errorf("status = %v, want SendFailed", res.Status)
	}
	if landed.Load() != 0 {
		t.Errorf("redirect was followed %d times", landed.Load())
	}
}

func TestTransportStopsWhenContextIsCancelled(t *testing.T) {
	ingest := &fakeIngest{hang: true}
	tr := testTransport(ingest)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	res := tr.Send(ctx, testEvents(1))
	if res.Status != SendFailed {
		t.Errorf("status = %v, want SendFailed", res.Status)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Send took %v after its context was cancelled", took)
	}
}

func TestNonRetryable(t *testing.T) {
	cases := map[int]bool{
		200: false, 202: false, 400: true, 401: true, 404: true,
		429: false, 500: false, 503: false, 0: false,
	}
	for code, want := range cases {
		if got := nonRetryable(code); got != want {
			t.Errorf("nonRetryable(%d) = %v, want %v", code, got, want)
		}
	}
}
