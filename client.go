package salopulse

import (
	"math/rand"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Config configures the SDK. Mirrors Salopulse::Configuration. Only DSN is
// required; everything else has sensible defaults.
type Config struct {
	// DSN is the connection string. If empty, the SALOPULSE_DSN env var is used.
	DSN string
	// Release identifies the deployed version. When set, a deploy event is
	// announced on Init.
	Release string
	// Service is the service name reported in the envelope.
	Service string
	// Environment is the deployment environment (e.g. "production").
	Environment string
	// SampleRate in [0,1] controls event sampling. Zero value is treated as 1.0
	// unless SampleRateSet is true.
	SampleRate float64
	// SampleRateSet must be true to honor a SampleRate of 0 (drop everything).
	// When false, a zero SampleRate means "use default 1.0".
	SampleRateSet bool
	// Enabled toggles the SDK. The zero value (false) is treated as enabled
	// unless EnabledSet is true and Enabled is false.
	Enabled bool
	// EnabledSet must be true to honor Enabled=false. When false, the SDK is
	// enabled by default.
	EnabledSet bool
	// BeforeSend, if set, can mutate or drop (return nil) each event before it
	// is buffered.
	BeforeSend func(*Event) *Event
	// Logger receives SDK warnings/errors. Defaults to a stderr logger.
	Logger Logger

	// FlushInterval is the background flush period (default 5s).
	FlushInterval time.Duration
	// FlushBatchSize is the max events per flush batch (default 100).
	FlushBatchSize int
	// MaxBufferSize bounds the in-memory buffer (default 10000).
	MaxBufferSize int
	// N1Threshold is the repeat count at which a fingerprint is flagged as N+1
	// (default 10).
	N1Threshold int
	// AppRoot is the application root used to mark in-app stack frames.
	AppRoot string

	// ReleaseMetadata carries optional sha/deployed_by/previous_release and any
	// extra keys for the deploy event.
	ReleaseMetadata map[string]string
}

// Client is the SDK runtime. Use the package-level functions (Init, Capture*,
// etc.) for the standard singleton; Client is exported for advanced/testing use.
type Client struct {
	mu          sync.Mutex
	cfg         Config
	dsn         *DSN
	buffer      *Buffer
	transport   *Transport
	flusher     *Flusher
	logger      Logger
	initialized bool
	enabled     bool
	sampleRate  float64
	n1Threshold int
}

// defaultClient is the package-level singleton driven by the top-level API.
var (
	defaultClient   = &Client{}
	defaultClientMu sync.Mutex
)

// Init configures and starts the package-level SDK client. It is safe to call
// without Init being successful: every public function is a graceful no-op when
// the SDK is disabled or the DSN is invalid. Init never panics into the host.
func Init(cfg Config) error {
	defaultClientMu.Lock()
	c := defaultClient
	defaultClientMu.Unlock()
	return c.Init(cfg)
}

// Init configures and starts this client.
func (c *Client) Init(cfg Config) (err error) {
	defer func() {
		if r := recover(); r != nil {
			// Never raise into the host app.
			err = nil
		}
	}()

	c.mu.Lock()
	defer c.mu.Unlock()

	if cfg.Logger == nil {
		cfg.Logger = defaultLogger()
	}
	c.logger = cfg.Logger

	// Resolve DSN from env if not provided.
	if strings.TrimSpace(cfg.DSN) == "" {
		cfg.DSN = os.Getenv("SALOPULSE_DSN")
	}

	// Enabled: default true unless explicitly disabled.
	enabled := true
	if cfg.EnabledSet {
		enabled = cfg.Enabled
	}

	// SampleRate: default 1.0 unless explicitly set.
	sampleRate := 1.0
	if cfg.SampleRateSet {
		sampleRate = cfg.SampleRate
	}

	n1 := cfg.N1Threshold
	if n1 <= 0 {
		n1 = 10
	}

	c.cfg = cfg
	c.enabled = enabled
	c.sampleRate = sampleRate
	c.n1Threshold = n1

	if !enabled {
		// Graceful no-op; not an error.
		c.initialized = true
		return nil
	}

	dsn, derr := ParseDSN(cfg.DSN)
	if derr != nil {
		// Invalid/missing DSN -> graceful no-op. Mark disabled, return the error
		// so callers can log it, but the SDK stays safe to call.
		c.enabled = false
		c.initialized = true
		c.logger.Warn("[Salopulse] disabled: " + derr.Error())
		return derr
	}
	c.dsn = dsn

	bufSize := cfg.MaxBufferSize
	if bufSize <= 0 {
		bufSize = DefaultMaxBufferSize
	}
	c.buffer = NewBuffer(bufSize)
	c.transport = NewTransport(dsn, Version, c.logger)
	c.flusher = NewFlusher(c.buffer, c.transport, cfg.FlushInterval, cfg.FlushBatchSize, c.logger)
	c.flusher.Start()
	c.initialized = true

	c.announceDeploy()
	return nil
}

// disabled reports whether the client should no-op.
func (c *Client) disabled() bool {
	return !c.initialized || !c.enabled || c.buffer == nil
}

// sample reports whether an event should be kept given the sample rate.
func (c *Client) sample() bool {
	if c.sampleRate >= 1.0 {
		return true
	}
	if c.sampleRate <= 0.0 {
		return false
	}
	return rand.Float64() < c.sampleRate
}

// buildEvent constructs an event with the standard envelope, mirroring
// Client#build_event. requestID may be "" (omitted). extraEnvelope adds keys
// such as database_dialect.
func (c *Client) buildEvent(eventType string, data map[string]any, requestID string, extraEnvelope map[string]any) *Event {
	env := Envelope{
		"sdk": SDKInfo{
			Version:  Version,
			Platform: Platform,
		},
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	}
	// Compact semantics: include nullable keys only when non-empty, matching the
	// Ruby SDK's .compact (which drops nil values).
	if requestID != "" {
		env["request_id"] = requestID
	}
	if c.cfg.Release != "" {
		env["release"] = c.cfg.Release
	}
	if c.cfg.Service != "" {
		env["service"] = c.cfg.Service
	}
	for k, v := range extraEnvelope {
		if v != nil {
			env[k] = v
		}
	}
	return &Event{Type: eventType, Data: data, Envelope: env}
}

// enqueue applies BeforeSend then pushes the event to the buffer.
func (c *Client) enqueue(e *Event) bool {
	if c.disabled() {
		return false
	}
	if c.cfg.BeforeSend != nil {
		e = c.cfg.BeforeSend(e)
		if e == nil {
			return false
		}
	}
	return c.buffer.Push(e)
}

// announceDeploy emits a deploy event when a release is configured. Mirrors
// Client#announce_deploy!.
func (c *Client) announceDeploy() {
	defer func() { _ = recover() }()

	if c.cfg.Release == "" {
		return
	}

	meta := c.cfg.ReleaseMetadata
	known := map[string]struct{}{"sha": {}, "deployed_by": {}, "previous_release": {}}
	extras := map[string]any{}
	for k, v := range meta {
		if _, ok := known[k]; !ok {
			extras[k] = v
		}
	}

	host, _ := os.Hostname()

	data := map[string]any{
		"release":     c.cfg.Release,
		"deployed_at": time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		"runtime":     "go " + strings.TrimPrefix(runtime.Version(), "go"),
		"framework":   "net/http",
		"host":        host,
	}
	if v, ok := meta["sha"]; ok && v != "" {
		data["sha"] = v
	}
	if v, ok := meta["deployed_by"]; ok && v != "" {
		data["deployed_by"] = v
	}
	if v, ok := meta["previous_release"]; ok && v != "" {
		data["previous_release"] = v
	}
	if len(extras) > 0 {
		data["metadata"] = extras
	}

	c.enqueue(c.buildEvent("deploy", data, "", nil))
}

// Flush blocks until buffered events are sent or the timeout elapses.
func (c *Client) Flush() {
	if c.disabled() || c.flusher == nil {
		return
	}
	c.flusher.FlushAll(5 * time.Second)
}

// Close flushes and stops the background flusher.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.initialized || c.flusher == nil {
		c.initialized = false
		return
	}
	c.flusher.Stop(5 * time.Second)
	c.initialized = false
}
