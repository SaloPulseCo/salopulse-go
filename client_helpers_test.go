package salopulse

import (
	"testing"
	"time"
)

const testDSN = "https://testkey@ingest.invalid"

// newTestClient returns a started client whose batches end up in ingest.
// The background sender is parked (one-hour interval); tests call Flush.
func newTestClient(t *testing.T, ingest *fakeIngest, cfg Config) (*Client, *memLogger) {
	t.Helper()
	logger := &memLogger{}
	if cfg.DSN == "" {
		cfg.DSN = testDSN
	}
	if cfg.Logger == nil {
		cfg.Logger = logger
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = ingest.httpClient()
	}
	if cfg.FlushInterval == 0 {
		cfg.FlushInterval = time.Hour
	}
	c := &Client{}
	if err := c.Init(cfg); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(c.Close)
	return c, logger
}

// useDefault makes c the package-level client for the duration of a test.
func useDefault(t *testing.T, c *Client) {
	t.Helper()
	defaultClientMu.Lock()
	old := defaultClient
	defaultClient = c
	defaultClientMu.Unlock()
	t.Cleanup(func() {
		defaultClientMu.Lock()
		defaultClient = old
		defaultClientMu.Unlock()
	})
}
