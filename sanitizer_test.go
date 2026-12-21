package salopulse

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
)

func scrubMap(t *testing.T, f *keyFilter, in any) map[string]any {
	t.Helper()
	out, ok := f.scrub(in).(map[string]any)
	if !ok {
		t.Fatalf("scrub returned %T, want a map", f.scrub(in))
	}
	if _, err := json.Marshal(out); err != nil {
		t.Fatalf("scrubbed value does not serialize: %v", err)
	}
	return out
}

func TestScrubMasksKeysByFragment(t *testing.T) {
	out := scrubMap(t, nil, map[string]any{
		"username":         "alice",
		"password":         "p1",
		"current_password": "p2",
		"clientSecret":     "p3",
		"apiKey":           "p4",
		"X-Api-Key":        "p5",
		"auth_token":       "p6",
		"cardPin":          "1234",
		"shipping":         "express",
	})
	for _, key := range []string{"password", "current_password", "clientSecret", "apiKey", "X-Api-Key", "auth_token", "cardPin"} {
		if out[key] != filtered {
			t.Errorf("%s = %v, want %s", key, out[key], filtered)
		}
	}
	if out["username"] != "alice" || out["shipping"] != "express" {
		t.Errorf("harmless keys were changed: %v", out)
	}
}

// The old sanitizer only walked map[string]any and []any.
func TestScrubWalksTypedContainers(t *testing.T) {
	type address struct {
		City     string `json:"city"`
		Password string `json:"password"`
	}
	out := scrubMap(t, nil, map[string]any{
		"strings": map[string]string{"password": "p", "plan": "pro"},
		"list":    []map[string]string{{"token": "t", "keep": "k"}},
		"struct":  address{City: "Izmir", Password: "p"},
		"pointer": &address{City: "Ankara", Password: "p"},
		"ints":    map[int]string{7: "seven"},
	})
	if got := out["strings"].(map[string]any); got["password"] != filtered || got["plan"] != "pro" {
		t.Errorf("map[string]string = %v", got)
	}
	if got := out["list"].([]any)[0].(map[string]any); got["token"] != filtered || got["keep"] != "k" {
		t.Errorf("[]map[string]string = %v", got)
	}
	for _, key := range []string{"struct", "pointer"} {
		got := out[key].(map[string]any)
		if got["password"] != filtered || got["city"] == "" {
			t.Errorf("%s = %v", key, got)
		}
	}
	if got := out["ints"].(map[string]any); got["7"] != "seven" {
		t.Errorf("map[int]string = %v", got)
	}
}

// One value JSON cannot carry used to fail the whole batch.
func TestScrubMakesEverythingSerializable(t *testing.T) {
	out := scrubMap(t, nil, map[string]any{
		"nan":      math.NaN(),
		"inf":      math.Inf(-1),
		"func":     func() {},
		"chan":     make(chan int),
		"err":      errors.New("boom"),
		"time":     time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		"duration": 1500 * time.Millisecond,
		"bytes":    []byte("raw \xff bytes"),
		"nil":      nil,
		"nilptr":   (*int)(nil),
		"number":   42,
		"float":    1.5,
	})
	if out["nan"] != "NaN" || out["inf"] != "-Inf" {
		t.Errorf("non-finite floats = %v, %v", out["nan"], out["inf"])
	}
	if out["err"] != "boom" {
		t.Errorf("error = %v", out["err"])
	}
	if out["time"] != "2026-12-21T10:00:00Z" {
		t.Errorf("time = %v", out["time"])
	}
	if out["duration"] != "1.5s" {
		t.Errorf("duration = %v", out["duration"])
	}
	if out["bytes"] != "raw ? bytes" {
		t.Errorf("bytes = %q", out["bytes"])
	}
	if out["number"] != 42 || out["float"] != 1.5 || out["nil"] != nil || out["nilptr"] != nil {
		t.Errorf("plain values changed: %v", out)
	}
	if _, ok := out["func"].(string); !ok {
		t.Errorf("func = %T, want a string", out["func"])
	}
}

type panickyStringer struct{}

func (panickyStringer) MarshalText() ([]byte, error) { panic("host bug") }

func TestScrubSurvivesPanickingValue(t *testing.T) {
	var f *keyFilter
	if got := f.scrub(map[string]any{"v": panickyStringer{}}); got != "[unreadable]" {
		t.Errorf("scrub = %v", got)
	}
}

func TestScrubLimits(t *testing.T) {
	long := strings.Repeat("x", 5000)
	many := map[string]any{}
	for i := 0; i < 250; i++ {
		many[strings.Repeat("k", 1+i%7)+string(rune('a'+i%26))+strings.Repeat("z", i/26)] = i
	}
	list := make([]any, 250)

	deep := map[string]any{"leaf": "value"}
	for i := 0; i < 12; i++ {
		deep = map[string]any{"level": deep}
	}

	out := scrubMap(t, nil, map[string]any{"long": long, "many": many, "list": list, "deep": deep})

	if got := out["long"].(string); len(got) != maxValueBytes || !strings.HasSuffix(got, truncationMark) {
		t.Errorf("long value: len=%d suffix ok=%v", len(got), strings.HasSuffix(got, truncationMark))
	}
	if got := len(out["many"].(map[string]any)); got != maxItems {
		t.Errorf("map entries = %d, want %d", got, maxItems)
	}
	if got := len(out["list"].([]any)); got != maxItems {
		t.Errorf("list items = %d, want %d", got, maxItems)
	}

	depth := 0
	var cur any = out["deep"]
	for {
		m, ok := cur.(map[string]any)
		if !ok {
			break
		}
		depth++
		cur = m["level"]
	}
	if cur != truncated {
		t.Errorf("deep structure ends in %v, want %s", cur, truncated)
	}
	if depth >= maxDepth {
		t.Errorf("kept %d levels, want fewer than %d", depth, maxDepth)
	}
}

func TestFitReplacesOversizedObjects(t *testing.T) {
	small := map[string]any{"a": "b"}
	if got := fit(small).(map[string]any); got["a"] != "b" {
		t.Errorf("small object changed: %v", got)
	}
	big := map[string]any{}
	for i := 0; i < 20; i++ {
		big[strings.Repeat("k", i+1)] = strings.Repeat("v", 1000)
	}
	got := fit(big).(map[string]any)
	if len(got) != 1 || got["_truncated"] != true {
		t.Errorf("oversized object = %v, want {_truncated: true}", got)
	}
}

func TestCustomFilterKeys(t *testing.T) {
	f := newKeyFilter([]string{"tc_kimlik", ""}, []*regexp.Regexp{regexp.MustCompile(`^X-Internal-`), nil})
	out := scrubMap(t, f, map[string]any{
		"tcKimlikNo":      "12345678901",
		"TC-KIMLIK":       "12345678901",
		"X-Internal-Hint": "h",
		"x-internal-hint": "kept: the pattern matches the key as written",
		"city":            "Izmir",
	})
	if out["tcKimlikNo"] != filtered || out["TC-KIMLIK"] != filtered || out["X-Internal-Hint"] != filtered {
		t.Errorf("custom keys not masked: %v", out)
	}
	if out["city"] != "Izmir" || out["x-internal-hint"] == filtered {
		t.Errorf("unrelated keys masked: %v", out)
	}
}

func TestScrubHashAndHeadersPublicAPI(t *testing.T) {
	out := ScrubHash(map[string]any{
		"username": "alice",
		"nested":   map[string]any{"api_key": "abc", "ok": "value"},
		"list":     []any{map[string]any{"token": "t", "keep": "k"}},
	}).(map[string]any)
	nested := out["nested"].(map[string]any)
	item := out["list"].([]any)[0].(map[string]any)
	if out["username"] != "alice" || nested["api_key"] != filtered || nested["ok"] != "value" || item["token"] != filtered || item["keep"] != "k" {
		t.Errorf("ScrubHash = %v", out)
	}

	headers := ScrubHeaders(map[string]string{
		"Authorization":       "Bearer xyz",
		"Proxy-Authorization": "Basic zzz",
		"Cookie":              "session=1",
		"X-Api-Key":           "k",
		"X-Csrf-Token":        "c",
		"Accept":              "application/json",
	})
	for _, key := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "X-Csrf-Token"} {
		if headers[key] != filtered {
			t.Errorf("%s = %v, want %s", key, headers[key], filtered)
		}
	}
	if headers["Accept"] != "application/json" {
		t.Errorf("Accept = %v", headers["Accept"])
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("ok", 10); got != "ok" {
		t.Errorf("short text changed: %q", got)
	}
	if got := cleanText("bad \xff byte", 100); got != "bad ? byte" {
		t.Errorf("invalid UTF-8: %q", got)
	}
	got := cleanText(strings.Repeat("é", 100), 51)
	if len(got) > 51 || !strings.HasSuffix(got, truncationMark) || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("cut text = %q (len %d)", got, len(got))
	}
}
