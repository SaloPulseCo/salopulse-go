package salopulse

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"
)

const (
	maxRetries  = 3
	backoffBase = 500 * time.Millisecond
)

type Transport struct {
	dsn        *DSN
	sdkVersion string
	client     *http.Client
	logger     Logger
	sleep      func(time.Duration)
}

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
		if code == http.StatusAccepted {
			return true
		}
		if nonRetryable(code) {
			return false
		}
		if attempt >= maxRetries {
			t.logger.Warn("[Salopulse] giving up after retries, last code did not succeed")
			return false
		}
		t.sleep(backoffBase * (1 << (attempt - 1)))
	}
	return false
}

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

func nonRetryable(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusTooManyRequests
}
