package salopulse

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type nopLogger struct{}

func (nopLogger) Warn(string)  {}
func (nopLogger) Error(string) {}

func newTestTransport(url string) *Transport {
	dsn := &DSN{APIKey: "k", Host: "h", Scheme: "http", IngestURL: url}
	tr := NewTransport(dsn, Version, nopLogger{})
	tr.sleep = func(time.Duration) {} // no real backoff in tests
	return tr
}

func sampleEvents() []*Event {
	return []*Event{{Type: "error", Data: map[string]any{"message": "x"}, Envelope: Envelope{}}}
}

func TestTransport_Success202(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("X-Api-Key") != "k" {
			t.Errorf("missing X-Api-Key header")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("wrong Content-Type")
		}
		if ua := r.Header.Get("User-Agent"); ua != "salopulse-go/"+Version {
			t.Errorf("User-Agent = %q", ua)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	tr := newTestTransport(srv.URL)
	if ok := tr.SendBatch(sampleEvents()); !ok {
		t.Error("expected success on 202")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("expected 1 request, got %d", got)
	}
}

func TestTransport_RetriesOn500ThenGivesUp(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	tr := newTestTransport(srv.URL)
	if ok := tr.SendBatch(sampleEvents()); ok {
		t.Error("expected failure after retries")
	}
	if got := atomic.LoadInt32(&hits); got != maxRetries {
		t.Errorf("expected %d attempts, got %d", maxRetries, got)
	}
}

func TestTransport_RetriesOn429(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&hits, 1)
		if n < 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	tr := newTestTransport(srv.URL)
	if ok := tr.SendBatch(sampleEvents()); !ok {
		t.Error("expected eventual success after 429 retry")
	}
	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("expected 2 attempts, got %d", got)
	}
}

func TestTransport_NoRetryOn400(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	tr := newTestTransport(srv.URL)
	if ok := tr.SendBatch(sampleEvents()); ok {
		t.Error("expected failure on 400")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("expected exactly 1 attempt (no retry), got %d", got)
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
