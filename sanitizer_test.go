package salopulse

import "testing"

func TestScrubHash(t *testing.T) {
	in := map[string]any{
		"username": "alice",
		"password": "secret",
		"nested": map[string]any{
			"api_key": "abc",
			"ok":      "value",
		},
		"list": []any{
			map[string]any{"token": "t", "keep": "k"},
		},
	}
	out := ScrubHash(in).(map[string]any)

	if out["username"] != "alice" {
		t.Errorf("username scrubbed unexpectedly: %v", out["username"])
	}
	if out["password"] != filtered {
		t.Errorf("password = %v, want %s", out["password"], filtered)
	}
	nested := out["nested"].(map[string]any)
	if nested["api_key"] != filtered {
		t.Errorf("nested api_key = %v", nested["api_key"])
	}
	if nested["ok"] != "value" {
		t.Errorf("nested ok = %v", nested["ok"])
	}
	item := out["list"].([]any)[0].(map[string]any)
	if item["token"] != filtered {
		t.Errorf("list token = %v", item["token"])
	}
	if item["keep"] != "k" {
		t.Errorf("list keep = %v", item["keep"])
	}
}

func TestScrubHeaders(t *testing.T) {
	in := map[string]string{
		"Authorization": "Bearer xyz",
		"Cookie":        "session=1",
		"X-Api-Key":     "k",
		"Accept":        "application/json",
	}
	out := ScrubHeaders(in)
	if out["Authorization"] != filtered {
		t.Errorf("Authorization = %v", out["Authorization"])
	}
	if out["Cookie"] != filtered {
		t.Errorf("Cookie = %v", out["Cookie"])
	}
	if out["X-Api-Key"] != filtered {
		t.Errorf("X-Api-Key = %v", out["X-Api-Key"])
	}
	if out["Accept"] != "application/json" {
		t.Errorf("Accept = %v", out["Accept"])
	}
}
