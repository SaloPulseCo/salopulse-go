package salopulse

import (
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultN1Threshold = 10
	shutdownTimeout    = 5 * time.Second
	// A second Init replaces the running client; the old one gets this long
	// to hand over what it still holds.
	reinitTimeout = 2 * time.Second

	timestampLayout = "2006-01-02T15:04:05.000Z07:00"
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
	// BeforeSend may change an event or return nil to drop it. A hook that
	// panics costs that one event.
	BeforeSend func(*Event) *Event
	Logger     Logger

	FlushInterval  time.Duration
	FlushBatchSize int
	MaxBufferSize  int
	N1Threshold    int
	AppRoot        string

	ReleaseMetadata map[string]string

	// HTTPClient sends the batches. Leave nil for the default; set it to go
	// through a proxy or to stub the network in tests. Redirects are never
	// followed.
	HTTPClient *http.Client

	// FilterKeys are extra keys to mask in headers, user context and tags.
	// They match like the built-in ones: anywhere in the key, ignoring case
	// and separators ("tc_kimlik" also masks "tcKimlikNo").
	FilterKeys []string
	// FilterKeyPatterns match against the key as written.
	FilterKeyPatterns []*regexp.Regexp

	// DisableSQLObfuscation sends queries as written. By default literal
	// values in captured SQL are replaced with "?".
	DisableSQLObfuscation bool

	// IgnoredErrors are never reported (matched with errors.Is).
	IgnoredErrors []error
	// IgnoredErrorClasses are error type names as shown in the dashboard
	// ("net.OpError", "myapp/store.NotFoundError"); they match anywhere in
	// the error's chain.
	IgnoredErrorClasses []string
	// IgnoredErrorPatterns match against the reported error type name.
	IgnoredErrorPatterns []*regexp.Regexp

	// DisableDeploys turns off the deploy event sent on Init when Release
	// is set.
	DisableDeploys bool
}

// Client owns the buffer, the transport and the background sender. The zero
// value is a disabled client; Init switches it on.
type Client struct {
	mu sync.Mutex // serializes Init and Close
	// rt is nil while the client is disabled. Everything a capture call
	// needs hangs off this one pointer, so capturing never shares mutable
	// state with Init or Close.
	rt              atomic.Pointer[runtimeState]
	deployedRelease string
}

// runtimeState is built once by Init and never changed afterwards.
type runtimeState struct {
	cfg         Config
	dsn         *DSN
	buffer      *Buffer
	transport   *Transport
	flusher     *Flusher
	logger      Logger
	sampleRate  float64
	n1Threshold int
	keys        *keyFilter
	guard       *guard
	frames      *frameClassifier
}

var (
	defaultClient   = &Client{}
	defaultClientMu sync.Mutex
)

func Init(cfg Config) error {
	return client().Init(cfg)
}

// Init configures and starts the client. An invalid DSN is returned as an
// error and leaves the SDK disabled; it never panics. Calling Init again
// replaces the running configuration.
func (c *Client) Init(cfg Config) (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cfg.Logger == nil {
		cfg.Logger = defaultLogger()
	}
	logger := Logger(quietLogger{cfg.Logger})

	defer func() {
		if r := recover(); r != nil {
			c.rt.Store(nil)
			err = fmt.Errorf("salopulse: init failed: %v", r)
			logger.Error("[Salopulse] init failed, SDK is disabled: " + fmt.Sprint(r))
		}
	}()

	// Stop what an earlier Init started; otherwise its goroutine and its
	// buffer would stay behind.
	if old := c.rt.Swap(nil); old != nil {
		old.flusher.Stop(reinitTimeout)
	}

	if strings.TrimSpace(cfg.DSN) == "" {
		cfg.DSN = os.Getenv("SALOPULSE_DSN")
	}

	if cfg.EnabledSet && !cfg.Enabled {
		return nil
	}

	dsn, derr := ParseDSN(cfg.DSN)
	if derr != nil {
		logger.Warn("[Salopulse] disabled: " + derr.Error())
		return derr
	}

	rt := &runtimeState{
		dsn:         dsn,
		logger:      logger,
		sampleRate:  normalizeSampleRate(&cfg, logger),
		n1Threshold: normalizeN1Threshold(&cfg, logger),
		keys:        newKeyFilter(cfg.FilterKeys, cfg.FilterKeyPatterns),
		guard:       newGuard(logger),
		frames:      newFrameClassifier(cfg.AppRoot),
	}
	normalizeDelivery(&cfg, logger)
	rt.cfg = cfg

	rt.buffer = NewBuffer(cfg.MaxBufferSize)
	rt.transport = newTransport(dsn, Version, logger, cfg.HTTPClient)
	rt.flusher = NewFlusher(rt.buffer, rt.transport, cfg.FlushInterval, cfg.FlushBatchSize, logger)
	rt.flusher.Start()
	c.rt.Store(rt)

	c.announceDeploy(rt)
	return nil
}

// The normalize functions replace values the SDK cannot work with by their
// defaults and say so, so a typo in a number can never break the sender.

func normalizeSampleRate(cfg *Config, logger Logger) float64 {
	if !cfg.SampleRateSet {
		return 1.0
	}
	rate := cfg.SampleRate
	if math.IsNaN(rate) || rate < 0 || rate > 1 {
		logger.Warn(fmt.Sprintf("[Salopulse] invalid SampleRate %v, using 1", rate))
		return 1.0
	}
	return rate
}

func normalizeN1Threshold(cfg *Config, logger Logger) int {
	switch {
	case cfg.N1Threshold == 0:
		return defaultN1Threshold
	case cfg.N1Threshold < 2:
		logger.Warn(fmt.Sprintf("[Salopulse] invalid N1Threshold %d, using %d", cfg.N1Threshold, defaultN1Threshold))
		return defaultN1Threshold
	}
	return cfg.N1Threshold
}

func normalizeDelivery(cfg *Config, logger Logger) {
	if cfg.FlushInterval < 0 {
		logger.Warn(fmt.Sprintf("[Salopulse] invalid FlushInterval %v, using %v", cfg.FlushInterval, defaultFlushInterval))
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = defaultFlushInterval
	}

	if cfg.FlushBatchSize < 0 {
		logger.Warn(fmt.Sprintf("[Salopulse] invalid FlushBatchSize %d, using %d", cfg.FlushBatchSize, defaultFlushBatchSize))
	}
	if cfg.FlushBatchSize <= 0 {
		cfg.FlushBatchSize = defaultFlushBatchSize
	}
	if cfg.FlushBatchSize > maxFlushBatchSize {
		logger.Warn(fmt.Sprintf("[Salopulse] FlushBatchSize %d is above the API limit, using %d", cfg.FlushBatchSize, maxFlushBatchSize))
		cfg.FlushBatchSize = maxFlushBatchSize
	}

	if cfg.MaxBufferSize < 0 {
		logger.Warn(fmt.Sprintf("[Salopulse] invalid MaxBufferSize %d, using %d", cfg.MaxBufferSize, DefaultMaxBufferSize))
	}
	if cfg.MaxBufferSize <= 0 {
		cfg.MaxBufferSize = DefaultMaxBufferSize
	}
}

func (c *Client) disabled() bool {
	return c.rt.Load() == nil
}

func (rt *runtimeState) roll() bool {
	if rt.sampleRate >= 1.0 {
		return true
	}
	if rt.sampleRate <= 0.0 {
		return false
	}
	return rand.Float64() < rt.sampleRate
}

// sampled decides whether an event is kept. Inside a request the decision
// is made once and kept, so a sampled request arrives with all of its
// events and an unsampled one with none.
func (rt *runtimeState) sampled(rc *RequestContext) bool {
	if rc == nil {
		return rt.roll()
	}
	return rc.sampleOnce(rt.roll)
}

func (rt *runtimeState) buildEvent(eventType string, data map[string]any, rc *RequestContext, extraEnvelope map[string]any) *Event {
	env := Envelope{
		"sdk": SDKInfo{
			Version:  Version,
			Platform: Platform,
		},
		"timestamp": time.Now().UTC().Format(timestampLayout),
	}
	if rc != nil {
		id, parent, source, tags := rc.envelopeFields()
		if id != "" {
			env["request_id"] = id
		}
		if parent != "" {
			env["parent_request_id"] = parent
		}
		if source != "" {
			env["source"] = source
		}
		if len(tags) > 0 {
			env["tags"] = rt.keys.scrub(tags)
		}
	}
	if rt.cfg.Release != "" {
		env["release"] = rt.cfg.Release
	}
	if rt.cfg.Environment != "" {
		env["environment"] = rt.cfg.Environment
	}
	if rt.cfg.Service != "" {
		env["service"] = rt.cfg.Service
	}
	for k, v := range extraEnvelope {
		if v != nil {
			env[k] = v
		}
	}
	return &Event{Type: eventType, Data: data, Envelope: env}
}

func (rt *runtimeState) enqueue(e *Event) bool {
	if rt.cfg.BeforeSend != nil {
		e = rt.runBeforeSend(e)
		if e == nil {
			return false
		}
	}
	return rt.buffer.Push(e)
}

// runBeforeSend calls the host's hook. A hook that panics costs that one
// event: sending the event anyway could leak what the hook was meant to
// remove.
func (rt *runtimeState) runBeforeSend(e *Event) (out *Event) {
	defer func() {
		if r := recover(); r != nil {
			rt.guard.report("before_send", r)
			out = nil
		}
	}()
	return rt.cfg.BeforeSend(e)
}

func (c *Client) announceDeploy(rt *runtimeState) {
	defer rt.guard.recoverAs("deploy announce")

	if rt.cfg.DisableDeploys || rt.cfg.Release == "" || rt.cfg.Release == c.deployedRelease {
		return
	}

	meta := rt.cfg.ReleaseMetadata
	known := map[string]struct{}{"sha": {}, "deployed_by": {}, "previous_release": {}}
	extras := map[string]any{}
	for k, v := range meta {
		if _, ok := known[k]; !ok {
			extras[k] = v
		}
	}

	host, _ := os.Hostname()

	data := map[string]any{
		"release":     rt.cfg.Release,
		"deployed_at": time.Now().UTC().Format(timestampLayout),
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

	if rt.enqueue(rt.buildEvent("deploy", data, nil, nil)) {
		c.deployedRelease = rt.cfg.Release
	}
}

// Flush sends what is waiting, for at most five seconds.
func (c *Client) Flush() {
	rt := c.rt.Load()
	if rt == nil {
		return
	}
	defer rt.guard.recoverAs("flush")
	rt.flusher.FlushAll(shutdownTimeout)
}

// Close sends what is waiting and stops the background sender. It returns
// within about five seconds even when the server does not answer. After
// Close every capture call is a no-op until Init is called again.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	rt := c.rt.Swap(nil)
	if rt == nil {
		return
	}
	defer rt.guard.recoverAs("close")
	rt.flusher.Stop(shutdownTimeout)
}
