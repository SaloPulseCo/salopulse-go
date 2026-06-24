package salopulse

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// ErrInvalidDSN is returned when a DSN string cannot be parsed into a valid
// SaloPulse endpoint. It is never raised into the host application; callers
// treat it as a signal to run as a graceful no-op.
var ErrInvalidDSN = errors.New("salopulse: invalid DSN")

// DSN holds the parsed connection details derived from a DSN string of the
// form: https://<api_key>@host[:port]
type DSN struct {
	APIKey    string
	Host      string
	Scheme    string
	IngestURL string
}

// ParseDSN parses a DSN string into a DSN value. It mirrors the Ruby SDK's
// Salopulse::DSN: the api_key is the URL userinfo and the ingest endpoint is
// "<scheme>://<host>[:port]/api/v1/ingest". A default port (80/443) is omitted
// from the ingest URL.
func ParseDSN(dsnString string) (*DSN, error) {
	if strings.TrimSpace(dsnString) == "" {
		return nil, fmt.Errorf("%w: DSN is empty", ErrInvalidDSN)
	}

	u, err := url.Parse(dsnString)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed URL", ErrInvalidDSN)
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: scheme must be http or https", ErrInvalidDSN)
	}

	if u.User == nil || u.User.String() == "" {
		return nil, fmt.Errorf("%w: api_key is missing", ErrInvalidDSN)
	}

	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: host is missing", ErrInvalidDSN)
	}

	// userinfo carries the api_key. The Ruby SDK uses the whole userinfo string
	// (URI#userinfo), so we match that: user[:password] joined by ":".
	apiKey := u.User.Username()
	if pw, ok := u.User.Password(); ok {
		apiKey = apiKey + ":" + pw
	}

	defaultPort := "80"
	if u.Scheme == "https" {
		defaultPort = "443"
	}

	port := u.Port()
	portPart := ""
	if port != "" && port != defaultPort {
		portPart = ":" + port
	}

	return &DSN{
		APIKey:    apiKey,
		Host:      host,
		Scheme:    u.Scheme,
		IngestURL: fmt.Sprintf("%s://%s%s/api/v1/ingest", u.Scheme, host, portPart),
	}, nil
}
