package salopulse

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var ErrInvalidDSN = errors.New("salopulse: invalid DSN")

type DSN struct {
	APIKey    string
	Host      string
	Scheme    string
	IngestURL string
}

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
