package salopulse_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	salopulse "github.com/mersieS/salopulse-go"
)

// These tests use the SDK the way an application does: from another package.
// There the compiler may inline Middleware into its caller, and the closures
// inside it are then named after that caller ("main.main.Middleware.func1.1")
// although their code lives in the SDK's own files.

type recordingTransport struct {
	mu     sync.Mutex
	events []map[string]any
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	var payload struct {
		Events []map[string]any `json:"events"`
	}
	_ = json.Unmarshal(body, &payload)
	rt.mu.Lock()
	rt.events = append(rt.events, payload.Events...)
	rt.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusAccepted,
		Header:     http.Header{},
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Request:    req,
	}, nil
}

func (rt *recordingTransport) errors() []map[string]any {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var out []map[string]any
	for _, e := range rt.events {
		if e["type"] == "error" {
			out = append(out, e)
		}
	}
	return out
}

type quietLogger struct{}

func (quietLogger) Warn(string)  {}
func (quietLogger) Error(string) {}

func TestStackHoldsNoSDKFramesWhenUsedFromAnotherPackage(t *testing.T) {
	_, thisFile, _, _ := runtime.Caller(0)
	sdkDir := path.Dir(thisFile)

	transport := &recordingTransport{}
	if err := salopulse.Init(salopulse.Config{
		DSN:           "https://key@ingest.invalid",
		HTTPClient:    &http.Client{Transport: transport},
		FlushInterval: time.Hour,
		Logger:        quietLogger{},
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(salopulse.Close)

	handler := salopulse.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	func() {
		defer func() { _ = recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p", nil))
	}()
	salopulse.CaptureException(context.Background(), errors.New("by hand"))
	salopulse.Flush()

	events := transport.errors()
	if len(events) != 2 {
		t.Fatalf("got %d error events, want 2", len(events))
	}
	for _, event := range events {
		data, _ := event["data"].(map[string]any)
		frames, _ := data["stack_frames"].([]any)
		if len(frames) == 0 {
			t.Fatalf("%v: no stack frames", data["message"])
		}
		for i, raw := range frames {
			frame, _ := raw.(map[string]any)
			file, _ := frame["abs_path"].(string)
			if path.Dir(file) == sdkDir && !strings.HasSuffix(file, "_test.go") {
				t.Errorf("%v: frame %d is the SDK's own code: %s in %v", data["message"], i, file, frame["method"])
			}
		}
		first, _ := frames[0].(map[string]any)
		if file, _ := first["abs_path"].(string); file != thisFile {
			t.Errorf("%v: first frame is %s, want the application code in %s", data["message"], file, thisFile)
		}
		// The API groups errors by the first line of stack_trace.
		trace, _ := data["stack_trace"].(string)
		if !strings.HasPrefix(trace, thisFile+":") {
			t.Errorf("%v: stack_trace starts with %.80q", data["message"], trace)
		}
	}
}
