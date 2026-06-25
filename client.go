package salopulse

import (
	"math/rand"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

type Config struct {
	DSN           string
	Release       string
	Service       string
	Environment   string
	SampleRate    float64
	SampleRateSet bool
	Enabled       bool
	EnabledSet    bool
	BeforeSend    func(*Event) *Event
	Logger        Logger

	FlushInterval  time.Duration
	FlushBatchSize int
	MaxBufferSize  int
	N1Threshold    int
	AppRoot        string

	ReleaseMetadata map[string]string
}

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

var (
	defaultClient   = &Client{}
	defaultClientMu sync.Mutex
)

func Init(cfg Config) error {
	defaultClientMu.Lock()
	c := defaultClient
	defaultClientMu.Unlock()
	return c.Init(cfg)
}

func (c *Client) Init(cfg Config) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = nil
		}
	}()

	c.mu.Lock()
	defer c.mu.Unlock()

	if cfg.Logger == nil {
		cfg.Logger = defaultLogger()
	}
	c.logger = cfg.Logger

	if strings.TrimSpace(cfg.DSN) == "" {
		cfg.DSN = os.Getenv("SALOPULSE_DSN")
	}

	enabled := true
	if cfg.EnabledSet {
		enabled = cfg.Enabled
	}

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
		c.initialized = true
		return nil
	}

	dsn, derr := ParseDSN(cfg.DSN)
	if derr != nil {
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

func (c *Client) disabled() bool {
	return !c.initialized || !c.enabled || c.buffer == nil
}

func (c *Client) sample() bool {
	if c.sampleRate >= 1.0 {
		return true
	}
	if c.sampleRate <= 0.0 {
		return false
	}
	return rand.Float64() < c.sampleRate
}

func (c *Client) buildEvent(eventType string, data map[string]any, requestID string, extraEnvelope map[string]any) *Event {
	env := Envelope{
		"sdk": SDKInfo{
			Version:  Version,
			Platform: Platform,
		},
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	}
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

func (c *Client) Flush() {
	if c.disabled() || c.flusher == nil {
		return
	}
	c.flusher.FlushAll(5 * time.Second)
}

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
