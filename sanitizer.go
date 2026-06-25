package salopulse

import "strings"

const filtered = "[FILTERED]"

var sensitiveKeys = map[string]struct{}{
	"password": {}, "password_confirmation": {}, "token": {}, "api_key": {},
	"secret": {}, "access_token": {}, "refresh_token": {}, "authorization": {},
	"cookie": {}, "credit_card": {}, "card_number": {}, "cvv": {}, "ssn": {},
}

var sensitiveHeaders = map[string]struct{}{
	"authorization": {}, "cookie": {}, "x-api-key": {}, "x-auth-token": {},
}

func sensitiveKey(key string) bool {
	_, ok := sensitiveKeys[strings.ToLower(key)]
	return ok
}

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
