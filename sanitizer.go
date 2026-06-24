package salopulse

import "strings"

// filtered is the placeholder substituted for sensitive values.
const filtered = "[FILTERED]"

// sensitiveKeys are parameter/user-context keys whose values are scrubbed.
// Mirrors Salopulse::Sanitizer::SENSITIVE_KEYS.
var sensitiveKeys = map[string]struct{}{
	"password": {}, "password_confirmation": {}, "token": {}, "api_key": {},
	"secret": {}, "access_token": {}, "refresh_token": {}, "authorization": {},
	"cookie": {}, "credit_card": {}, "card_number": {}, "cvv": {}, "ssn": {},
}

// sensitiveHeaders are header names whose values are scrubbed. Mirrors
// Salopulse::Sanitizer::SENSITIVE_HEADERS.
var sensitiveHeaders = map[string]struct{}{
	"authorization": {}, "cookie": {}, "x-api-key": {}, "x-auth-token": {},
}

// sensitiveKey reports whether a key (case-insensitive) holds sensitive data.
func sensitiveKey(key string) bool {
	_, ok := sensitiveKeys[strings.ToLower(key)]
	return ok
}

// ScrubHash recursively scrubs sensitive values out of a map/slice structure,
// mirroring Salopulse::Sanitizer.scrub_hash. Non-container values pass through.
func ScrubHash(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if sensitiveKey(k) {
				out[k] = filtered
			} else {
				out[k] = ScrubHash(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, val := range v {
			out[i] = ScrubHash(val)
		}
		return out
	default:
		return value
	}
}

// ScrubHeaders filters sensitive header values (case-insensitive name match),
// mirroring Salopulse::Sanitizer.scrub_headers.
func ScrubHeaders(headers map[string]string) map[string]any {
	out := make(map[string]any, len(headers))
	for k, v := range headers {
		if _, ok := sensitiveHeaders[strings.ToLower(k)]; ok {
			out[k] = filtered
		} else {
			out[k] = v
		}
	}
	return out
}
