package salopulse

import (
	"context"
	"errors"
	"math"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInitWithInvalidDSNReturnsErrorAndStaysDisabled(t *testing.T) {
	t.Setenv("SALOPULSE_DSN", "")
	for _, dsn := range []string{"", "not-a-dsn", "ftp://key@host", "https://host-without-key"} {
		c := &Client{}
		logger := &memLogger{}
		err := c.Init(Config{DSN: dsn, Logger: logger})
		if !errors.Is(err, ErrInvalidDSN) {
			t.Errorf("Init(%q) error = %v, want ErrInvalidDSN", dsn, err)
		}
		if !c.disabled() {
			t.Errorf("Init(%q): client should stay disabled", dsn)
		}
		if logger.count("disabled") != 1 {
			t.Errorf("Init(%q): the reason was not logged: %q", dsn, logger.all())
		}
		// Every call is a quiet no-op.
		c.CaptureException(context.Background(), errors.New("x"))
		c.CaptureMessage(context.Background(), "x", "info")
		c.CaptureSQL(context.Background(), "SELECT 1", 1, 1)
		c.Flush()
		c.Close()
	}
}

func TestDisabledClientSendsNothing(t *testing.T) {
	ingest := &fakeIngest{}
	c := &Client{}
	if err := c.Init(Config{DSN: testDSN, Enabled: false, EnabledSet: true, HTTPClient: ingest.httpClient(), Release: "v1"}); err != nil {
		t.Fatal(err)
	}
	c.CaptureMessage(context.Background(), "x", "info")
	c.Flush()
	c.Close()
	if ingest.requestCount() != 0 {
		t.Errorf("a disabled client made %d requests", ingest.requestCount())
	}
}

func TestDSNFallsBackToEnvironment(t *testing.T) {
	t.Setenv("SALOPULSE_DSN", testDSN)
	ingest := &fakeIngest{}
	c := &Client{}
	if err := c.Init(Config{HTTPClient: ingest.httpClient(), Logger: &memLogger{}, FlushInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.CaptureMessage(context.Background(), "x", "info")
	c.Flush()
	if len(ingest.byType("error")) != 1 {
		t.Error("event was not delivered with the DSN from the environment")
	}
}

// Every Init used to start a sender goroutine that nothing ever stopped.
func TestSecondInitDoesNotLeakGoroutines(t *testing.T) {
	ingest := &fakeIngest{}
	before := runtime.NumGoroutine()
	c := &Client{}
	for i := 0; i < 30; i++ {
		if err := c.Init(Config{DSN: testDSN, HTTPClient: ingest.httpClient(), Logger: &memLogger{}, FlushInterval: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "old senders to stop", func() bool { return runtime.NumGoroutine() <= before+2 })
	c.Close()
	waitFor(t, "the last sender to stop", func() bool { return runtime.NumGoroutine() <= before+1 })
}

func TestSecondInitHandsOverBufferedEvents(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	c.CaptureMessage(context.Background(), "before re-init", "info")
	if err := c.Init(Config{DSN: testDSN, HTTPClient: ingest.httpClient(), Logger: &memLogger{}, FlushInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if len(ingest.byType("error")) != 1 {
		t.Error("events buffered before the second Init were lost")
	}
}

// Run with -race: Close and Init used to write fields the capture calls
// read without a lock.
func TestCloseAndInitWhileCapturing(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	useDefault(t, c)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, rc := requestCtx("/busy")
			for {
				select {
				case <-stop:
					return
				default:
				}
				c.CaptureMessage(ctx, "m", "info")
				c.CaptureSQL(ctx, "SELECT 1", 1, 1)
				c.CaptureException(ctx, errors.New("e"))
				_ = ScrubHash(map[string]any{"a": 1})
				rc.SetUser(map[string]any{"id": 1})
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	c.Close()
	if err := c.Init(Config{DSN: testDSN, HTTPClient: ingest.httpClient(), Logger: &memLogger{}, FlushInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	c.Close()
	close(stop)
	wg.Wait()
}

func TestCloseIsBoundedWhenServerHangs(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the shutdown timeout")
	}
	ingest := &fakeIngest{hang: true}
	c, logger := newTestClient(t, ingest, Config{FlushInterval: 10 * time.Millisecond})
	for i := 0; i < 300; i++ {
		c.CaptureMessage(context.Background(), "m", "info")
	}
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	c.Close()
	if took := time.Since(start); took > shutdownTimeout+2*time.Second {
		t.Errorf("Close took %v, want about %v", took, shutdownTimeout)
	}
	if logger.count("300 could not be delivered") != 1 {
		t.Errorf("abandoned events were not reported:\n%s", logger.all())
	}
}

func TestInvalidNumbersFallBackToDefaultsWithAWarning(t *testing.T) {
	ingest := &fakeIngest{}
	c, logger := newTestClient(t, ingest, Config{
		SampleRate:     7,
		SampleRateSet:  true,
		N1Threshold:    1,
		FlushInterval:  -time.Second,
		FlushBatchSize: 5000,
		MaxBufferSize:  -1,
	})
	rt := c.rt.Load()
	if rt.sampleRate != 1.0 || rt.n1Threshold != defaultN1Threshold {
		t.Errorf("sampleRate=%v n1=%d", rt.sampleRate, rt.n1Threshold)
	}
	if rt.cfg.FlushInterval != defaultFlushInterval || rt.cfg.FlushBatchSize != maxFlushBatchSize || rt.cfg.MaxBufferSize != DefaultMaxBufferSize {
		t.Errorf("delivery settings = %v / %d / %d", rt.cfg.FlushInterval, rt.cfg.FlushBatchSize, rt.cfg.MaxBufferSize)
	}
	for _, name := range []string{"SampleRate", "N1Threshold", "FlushInterval", "FlushBatchSize", "MaxBufferSize"} {
		if logger.count(name) != 1 {
			t.Errorf("no warning for %s:\n%s", name, logger.all())
		}
	}

	c2, logger2 := newTestClient(t, ingest, Config{SampleRate: math.NaN(), SampleRateSet: true})
	if c2.rt.Load().sampleRate != 1.0 || logger2.count("SampleRate") != 1 {
		t.Errorf("NaN sample rate was accepted")
	}

	// Valid values and unset values stay quiet.
	_, logger3 := newTestClient(t, ingest, Config{SampleRate: 0, SampleRateSet: true, N1Threshold: 2, FlushBatchSize: 1000})
	if logger3.count("invalid") != 0 || logger3.count("above the API limit") != 0 {
		t.Errorf("unexpected warnings:\n%s", logger3.all())
	}
}

func TestSampleRateZeroDropsEverything(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{SampleRate: 0, SampleRateSet: true})
	c.CaptureMessage(context.Background(), "x", "info")
	c.Flush()
	if got := len(ingest.accepted()); got != 0 {
		t.Errorf("events = %d, want 0", got)
	}
}

func TestDeployAnnouncedOncePerRelease(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{
		Release:         "v1.2.3",
		ReleaseMetadata: map[string]string{"sha": "abc", "deployed_by": "ci", "region": "eu"},
	})
	c.Flush()
	reinit := func(cfg Config) {
		cfg.DSN, cfg.HTTPClient, cfg.Logger, cfg.FlushInterval = testDSN, ingest.httpClient(), &memLogger{}, time.Hour
		if err := c.Init(cfg); err != nil {
			t.Fatal(err)
		}
		c.Flush()
	}
	reinit(Config{Release: "v1.2.3"})                       // same release again: no second deploy
	reinit(Config{Release: "v1.2.4"})                       // a new release: announced
	reinit(Config{Release: "v1.2.5", DisableDeploys: true}) // switched off

	deploys := ingest.byType("deploy")
	if len(deploys) != 2 {
		t.Fatalf("deploy events = %d, want 2", len(deploys))
	}
	data := eventData(deploys[0])
	if data["release"] != "v1.2.3" || data["sha"] != "abc" || data["deployed_by"] != "ci" {
		t.Errorf("deploy data = %v", data)
	}
	if meta, _ := data["metadata"].(map[string]any); meta["region"] != "eu" {
		t.Errorf("metadata = %v", data["metadata"])
	}
	if !strings.HasPrefix(data["runtime"].(string), "go ") {
		t.Errorf("runtime = %v", data["runtime"])
	}
	if eventData(deploys[1])["release"] != "v1.2.4" {
		t.Errorf("second deploy = %v", eventData(deploys[1]))
	}
}

// A hook of the host application that panics costs one event, nothing more.
func TestBeforeSendPanicCostsOneEvent(t *testing.T) {
	ingest := &fakeIngest{}
	c, logger := newTestClient(t, ingest, Config{
		BeforeSend: func(e *Event) *Event {
			switch e.Data["message"] {
			case "explode":
				panic("bug in the customer's hook")
			case "drop":
				return nil
			}
			e.Data["seen"] = true
			return e
		},
	})
	ctx, rc := requestCtx("/hook")
	c.CaptureMessage(ctx, "explode", "info")
	c.CaptureMessage(ctx, "explode", "info")
	c.CaptureMessage(ctx, "drop", "info")
	c.CaptureMessage(ctx, "keep", "info")
	c.CaptureSQL(ctx, "SELECT 1", 1, 1)
	c.rt.Load().flushRequestScopeEvents(rc)
	c.Flush()

	events := ingest.accepted()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (keep + sql)", len(events))
	}
	for _, e := range events {
		if eventData(e)["seen"] != true {
			t.Errorf("event skipped the hook: %v", e)
		}
	}
	if logger.count("before_send failed") != 1 {
		t.Errorf("want exactly one log line for the failing hook:\n%s", logger.all())
	}
}

type panickyError struct{}

func (panickyError) Error() string { panic("Error() is broken") }

func TestCaptureNeverPanicsIntoTheApplication(t *testing.T) {
	ingest := &fakeIngest{}
	c, _ := newTestClient(t, ingest, Config{})
	ctx, rc := requestCtx("/x")
	rc.SetUser(map[string]any{"v": panickyStringer{}})

	c.CaptureException(ctx, panickyError{})
	c.CaptureException(ctx, errors.New("after"))
	c.CaptureSQL(ctx, "SELECT '\xff", 1, 1)
	c.Flush()
	if got := len(ingest.byType("error")); got != 2 {
		t.Errorf("error events = %d, want 2", got)
	}
}

type panickyLogger struct{}

func (panickyLogger) Warn(string)  { panic("logger bug") }
func (panickyLogger) Error(string) { panic("logger bug") }

func TestPanickingLoggerDoesNotStopDelivery(t *testing.T) {
	ingest := &fakeIngest{respond: func(n int) fakeResponse {
		if n == 1 {
			return fakeResponse{code: 400} // makes the sender log a loss
		}
		return fakeResponse{code: 202}
	}}
	c, _ := newTestClient(t, ingest, Config{Logger: panickyLogger{}, N1Threshold: 1})
	c.CaptureMessage(context.Background(), "lost", "info")
	c.Flush()
	c.CaptureMessage(context.Background(), "kept", "info")
	c.Flush()
	c.Close()
	if got := len(ingest.byType("error")); got != 1 {
		t.Errorf("delivered = %d, want 1 (a panicking logger must not jam the sender)", got)
	}
}
