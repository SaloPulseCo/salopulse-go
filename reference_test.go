package salopulse

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/ruby_reference.json holds outputs produced by the Ruby SDK
// (SqlObfuscator, Sanitizer.sensitive_key?, Text.clean). The Go port has to
// agree with it case by case.
type rubyReference struct {
	SQL []struct {
		SQL     string `json:"sql"`
		Dialect string `json:"dialect"`
		Want    string `json:"want"`
	} `json:"sql"`
	Keys []struct {
		Key  string `json:"key"`
		Want bool   `json:"want"`
	} `json:"keys"`
	Text []struct {
		Input string `json:"input"`
		Max   int    `json:"max"`
		Want  string `json:"want"`
	} `json:"text"`
}

func loadRubyReference(t *testing.T) rubyReference {
	t.Helper()
	raw, err := os.ReadFile("testdata/ruby_reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref rubyReference
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestObfuscateSQLMatchesRubyReference(t *testing.T) {
	ref := loadRubyReference(t)
	if len(ref.SQL) == 0 {
		t.Fatal("no reference cases")
	}
	for _, c := range ref.SQL {
		if got := obfuscateSQL(c.SQL, c.Dialect); got != c.Want {
			t.Errorf("dialect=%s\n  sql:  %q\n  got:  %q\n  want: %q", c.Dialect, c.SQL, got, c.Want)
		}
	}
}

func TestSensitiveKeyMatchesRubyReference(t *testing.T) {
	ref := loadRubyReference(t)
	var f *keyFilter
	for _, c := range ref.Keys {
		if got := f.sensitive(c.Key); got != c.Want {
			t.Errorf("sensitive(%q) = %v, want %v", c.Key, got, c.Want)
		}
	}
}

func TestCleanTextMatchesRubyReference(t *testing.T) {
	ref := loadRubyReference(t)
	for _, c := range ref.Text {
		if got := cleanText(c.Input, c.Max); got != c.Want {
			t.Errorf("cleanText(len=%d, %d): got len %d, want len %d", len(c.Input), c.Max, len(got), len(c.Want))
		}
	}
}
