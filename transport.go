package salopulse

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	maxRetries  = 3
	backoffBase = 500 * time.Millisecond

	defaultRetryAfter = 60 * time.Second
	maxRetryAfter     = 300 * time.Second

	requestTimeout = 15 * time.Second
	// Enough to read any answer the API gives; the rest of a larger body is
	// not worth waiting for.
	maxResponseDrain = 64 << 10
)

// SendStatus is the outcome of sending one batch.
type SendStatus int

const (
	// SendOK: the server accepted the batch (any 2xx answer).
	SendOK SendStatus = iota
	// SendFailed: the batch was refused or could not be delivered.
	SendFailed
	// SendRateLimited: the server answered 429. The batch should be sent
	// again after RetryAfter.
	SendRateLimited
)

// SendResult describes what happened to a batch.
type SendResult struct {
	Status SendStatus
	// RetryAfter is how long the server asked us to wait (429 only).
	RetryAfter time.Duration
	// Skipped counts events left out of the request because they could not
	// be turned into JSON.
	Skipped int
}

type Transport struct {
	dsn        *DSN
	sdkVersion string
	client     *http.Client
	logger     Logger
	// sleep waits for d or until ctx is done; it reports whether the full
	// time passed. Replaced in tests.
	sleep func(ctx context.Context, d time.Duration) bool
	// ownsConnections is true when the SDK built the HTTP transport itself
	// and may close its idle connections on shutdown.
	ownsConnections bool
}

func NewTransport(dsn *DSN, sdkVersion string, logger Logger) *Transport {
	return newTransport(dsn, sdkVersion, logger, nil)
}

func newTransport(dsn *DSN, sdkVersion string, logger Logger, custom *http.Client) *Transport {
	if logger == nil {
		logger = defaultLogger()
	}
	t := &Transport{dsn: dsn, sdkVersion: sdkVersion, logger: logger, sleep: sleepContext}

	var client http.Client
	if custom != nil {
		client = *custom
	} else {
		// A private copy of the default transport: proxy settings from the
		// environment still apply, but the SDK's connections are its own.
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := base.Clone()
			tr.MaxIdleConnsPerHost = 2
			client.Transport = tr
			t.ownsConnections = true
		}
	}
	if client.Timeout <= 0 {
		client.Timeout = requestTimeout
	}
	// Following a redirect turns the POST into a GET, and a 200 from
	// whatever page answers would then read as "delivered".
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	t.client = &client
	return t
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// SendBatch sends events and reports whether the server accepted them.
// Kept for compatibility; Send returns the full result.
func (t *Transport) SendBatch(events []*Event) bool {
	return t.Send(context.Background(), events).Status == SendOK
}

// Send posts one batch. It retries server errors and network failures with
// a short backoff, never retries a 4xx answer, and hands a 429 back to the
// caller so the same batch can be sent again later.
func (t *Transport) Send(ctx context.Context, events []*Event) SendResult {
	if len(events) == 0 {
		return SendResult{Status: SendOK}
	}

	body, skipped := encodeBatch(events)
	if body == nil {
		return SendResult{Status: SendOK, Skipped: skipped}
	}

	for attempt := 1; ; attempt++ {
		code, retryAfter := t.post(ctx, body)
		switch {
		case code >= 200 && code < 300:
			return SendResult{Status: SendOK, Skipped: skipped}
		case code == http.StatusTooManyRequests:
			// The server asked us to slow down: retrying right away would
			// only add to the load.
			return SendResult{Status: SendRateLimited, RetryAfter: retryAfter, Skipped: skipped}
		case code >= 400 && code < 500:
			return SendResult{Status: SendFailed, Skipped: skipped}
		}

		if attempt >= maxRetries {
			t.logger.Warn("[Salopulse] giving up after " + strconv.Itoa(attempt) + " attempts, last code=" + strconv.Itoa(code))
			return SendResult{Status: SendFailed, Skipped: skipped}
		}
		if !t.sleep(ctx, backoffBase*(1<<(attempt-1))) {
			return SendResult{Status: SendFailed, Skipped: skipped}
		}
	}
}

// encodeBatch builds the request body event by event: one event that cannot
// become JSON must not take the other 99 with it.
func encodeBatch(events []*Event) (body []byte, skipped int) {
	var buf bytes.Buffer
	buf.WriteString(`{"events":[`)
	written := 0
	for _, e := range events {
		part, ok := encodeEvent(e)
		if !ok {
			skipped++
			continue
		}
		if written > 0 {
			buf.WriteByte(',')
		}
		buf.Write(part)
		written++
	}
	if written == 0 {
		return nil, skipped
	}
	buf.WriteString("]}")
	return buf.Bytes(), skipped
}

func encodeEvent(e *Event) (part []byte, ok bool) {
	defer func() {
		// A MarshalJSON method of the host application may panic.
		if recover() != nil {
			part, ok = nil, false
		}
	}()
	if e == nil {
		return nil, false
	}
	part, err := json.Marshal(e)
	return part, err == nil
}

// post returns the HTTP status (0 when no answer arrived) and, for a 429,
// how long the server asked us to wait.
func (t *Transport) post(ctx context.Context, body []byte) (int, time.Duration) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.dsn.IngestURL, bytes.NewReader(body))
	if err != nil {
		t.logger.Warn("[Salopulse] failed to build request: " + err.Error())
		return 0, 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", t.dsn.APIKey)
	req.Header.Set("User-Agent", "salopulse-go/"+t.sdkVersion)

	resp, err := t.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			t.logger.Warn("[Salopulse] transport error: " + err.Error())
		}
		return 0, 0
	}
	// Reading the body to its end lets the connection be reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseDrain))
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return resp.StatusCode, parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	return resp.StatusCode, 0
}

func parseRetryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return defaultRetryAfter
	}
	d := time.Duration(seconds) * time.Second
	if d < time.Second {
		return time.Second
	}
	if d > maxRetryAfter {
		return maxRetryAfter
	}
	return d
}

func (t *Transport) closeIdle() {
	if t.ownsConnections {
		t.client.CloseIdleConnections()
	}
}

// nonRetryable reports whether a status must not be sent again as is.
func nonRetryable(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusTooManyRequests
}
