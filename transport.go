package salopulse

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const (
	// maxRetries is the maximum number of POST attempts per batch.
	maxRetries = 3
	// backoffBase is the base delay for exponential backoff.
	backoffBase = 500 * time.Millisecond
)

// Transport POSTs batches of events to the ingest endpoint. It mirrors the Ruby
// SDK's Salopulse::Transport: 202 means success, 5xx and 429 are retried with
// exponential backoff (base 500ms, max 3 attempts), other 4xx are not retried.
type Transport struct {
	dsn        *DSN
	sdkVersion string
	client     *http.Client
	logger     Logger
	// sleep is overridable in tests to avoid real backoff delays.
	sleep func(time.Duration)
}

// NewTransport builds a Transport for the given DSN.
func NewTransport(dsn *DSN, sdkVersion string, logger Logger) *Transport {
	return &Transport{
		dsn:        dsn,
		sdkVersion: sdkVersion,
		logger:     logger,
		client: &http.Client{
			Timeout: 15 * time.Second,
		},
		sleep: time.Sleep,
	}
}

// SendBatch sends events and reports whether the backend accepted them. An
// empty batch is a no-op success. It never returns an error: transport failures
// are logged and surfaced as a false result, never raised into the host app.
func (t *Transport) SendBatch(events []*Event) bool {
	if len(events) == 0 {
		return true
	}

	body, err := json.Marshal(batch{Events: events})
	if err != nil {
		t.logger.Warn("[Salopulse] failed to marshal batch: " + err.Error())
		return false
	}

	for attempt := 1; attempt <= maxRetries; attempt++ {
		code := t.post(body)
		if code == http.StatusAccepted { // 202
			return true
		}
		if nonRetryable(code) {
			return false
		}
		if attempt >= maxRetries {
			t.logger.Warn("[Salopulse] giving up after retries, last code did not succeed")
			return false
		}
		// backoff: base * 2^(attempt-1)
		t.sleep(backoffBase * (1 << (attempt - 1)))
	}
	return false
}

// post performs a single POST and returns the HTTP status code (0 on error).
func (t *Transport) post(body []byte) int {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, t.dsn.IngestURL, bytes.NewReader(body))
	if err != nil {
		t.logger.Warn("[Salopulse] failed to build request: " + err.Error())
		return 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", t.dsn.APIKey)
	req.Header.Set("User-Agent", "salopulse-go/"+t.sdkVersion)

	resp, err := t.client.Do(req)
	if err != nil {
		t.logger.Warn("[Salopulse] transport error: " + err.Error())
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// nonRetryable reports whether a 4xx (other than 429) status should not be
// retried. A code of 0 (network error) is retryable.
func nonRetryable(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusTooManyRequests
}
