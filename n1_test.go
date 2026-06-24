package salopulse

import (
	"context"
	"testing"
)

func TestFingerprintNormalizes(t *testing.T) {
	a := Fingerprint("SELECT * FROM users WHERE id = 1")
	b := Fingerprint("select *  from users where id = 42")
	if a != b {
		t.Errorf("expected matching fingerprints:\n a=%q\n b=%q", a, b)
	}
	c := Fingerprint("SELECT * FROM users WHERE name = 'bob'")
	d := Fingerprint("SELECT * FROM users WHERE name = 'alice'")
	if c != d {
		t.Errorf("string literals should normalize equal:\n c=%q\n d=%q", c, d)
	}
	in := Fingerprint("SELECT * FROM users WHERE id IN (1, 2, 3)")
	want := "select * from users where id in (?)"
	if in != want {
		t.Errorf("IN clause = %q, want %q", in, want)
	}
}

func TestN1Detection(t *testing.T) {
	c := &Client{}
	if err := c.Init(Config{
		DSN:           "https://k@example.com",
		SampleRate:    1.0,
		SampleRateSet: true,
		N1Threshold:   3,
	}); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer c.Close()

	rc := NewRequestContext("/n1", "GET")
	ctx := WithRequestContext(context.Background(), rc)

	// Same fingerprint repeated to/over the threshold.
	for i := 0; i < 3; i++ {
		c.CaptureSQL(ctx, "SELECT * FROM posts WHERE user_id = 5", 2, 1)
	}
	// A distinct query below threshold.
	c.CaptureSQL(ctx, "SELECT * FROM accounts WHERE id = 9", 1, 1)

	events := rc.drainSQLForFlush(c.n1Threshold)
	if len(events) != 4 {
		t.Fatalf("expected 4 sql events, got %d", len(events))
	}

	n1Count := 0
	for _, e := range events {
		if v, _ := e.Data["n1_detected"].(bool); v {
			n1Count++
		}
	}
	if n1Count != 3 {
		t.Errorf("expected 3 events flagged n1_detected, got %d", n1Count)
	}
}

func TestN1BelowThresholdNotFlagged(t *testing.T) {
	c := &Client{}
	if err := c.Init(Config{
		DSN:           "https://k@example.com",
		SampleRate:    1.0,
		SampleRateSet: true,
		N1Threshold:   10,
	}); err != nil {
		t.Fatalf("init: %v", err)
	}
	defer c.Close()

	rc := NewRequestContext("/ok", "GET")
	ctx := WithRequestContext(context.Background(), rc)
	for i := 0; i < 3; i++ {
		c.CaptureSQL(ctx, "SELECT * FROM posts WHERE user_id = 5", 2, 1)
	}
	for _, e := range rc.drainSQLForFlush(c.n1Threshold) {
		if v, _ := e.Data["n1_detected"].(bool); v {
			t.Error("did not expect n1_detected below threshold")
		}
	}
}
