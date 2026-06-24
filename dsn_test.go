package salopulse

import "testing"

func TestParseDSN_Valid(t *testing.T) {
	cases := []struct {
		name   string
		dsn    string
		apiKey string
		host   string
		scheme string
		ingest string
	}{
		{
			name:   "https default port omitted",
			dsn:    "https://abc123@ingest.salopulse.dev",
			apiKey: "abc123",
			host:   "ingest.salopulse.dev",
			scheme: "https",
			ingest: "https://ingest.salopulse.dev/api/v1/ingest",
		},
		{
			name:   "http custom port kept",
			dsn:    "http://key@localhost:4000",
			apiKey: "key",
			host:   "localhost",
			scheme: "http",
			ingest: "http://localhost:4000/api/v1/ingest",
		},
		{
			name:   "https explicit 443 omitted",
			dsn:    "https://k@example.com:443",
			apiKey: "k",
			host:   "example.com",
			scheme: "https",
			ingest: "https://example.com/api/v1/ingest",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := ParseDSN(tc.dsn)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if d.APIKey != tc.apiKey {
				t.Errorf("APIKey = %q, want %q", d.APIKey, tc.apiKey)
			}
			if d.Host != tc.host {
				t.Errorf("Host = %q, want %q", d.Host, tc.host)
			}
			if d.Scheme != tc.scheme {
				t.Errorf("Scheme = %q, want %q", d.Scheme, tc.scheme)
			}
			if d.IngestURL != tc.ingest {
				t.Errorf("IngestURL = %q, want %q", d.IngestURL, tc.ingest)
			}
		})
	}
}

func TestParseDSN_Invalid(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
	}{
		{"empty", ""},
		{"whitespace", "   "},
		{"no scheme", "ingest.salopulse.dev"},
		{"bad scheme", "ftp://key@host"},
		{"missing api key", "https://ingest.salopulse.dev"},
		{"missing host", "https://key@"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseDSN(tc.dsn); err == nil {
				t.Errorf("expected error for %q, got nil", tc.dsn)
			}
		})
	}
}
