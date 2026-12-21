package salopulse

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	filtered  = "[FILTERED]"
	truncated = "[TRUNCATED]"

	maxValueBytes = 1024
	maxKeyBytes   = 256
	maxItems      = 100
	maxDepth      = 8
	// The API replaces a params or headers object larger than this with the
	// same marker, so sending more would only waste the host's bandwidth.
	maxJSONBytes = 8192
)

// Matched anywhere in the key once case and separators are removed, so
// "current_password", "clientSecret" and "X-Api-Key" are all caught.
var sensitiveFragments = []string{
	"password", "passwd", "secret", "token", "apikey", "authorization",
	"cookie", "credential", "creditcard", "cardnumber", "securitycode",
	"privatekey", "accesskey", "sessionid",
}

// Short names that would match unrelated keys as a fragment ("pin" in
// "shipping"), so they only count as a whole word of the key.
var sensitiveWords = map[string]struct{}{
	"ssn": {}, "cvv": {}, "cvc": {}, "otp": {}, "pin": {}, "pwd": {},
}

// keyFilter decides which keys are masked. The zero value (and nil) applies
// only the built-in rules.
type keyFilter struct {
	fragments []string
	patterns  []*regexp.Regexp
}

func newKeyFilter(keys []string, patterns []*regexp.Regexp) *keyFilter {
	f := &keyFilter{}
	for _, k := range keys {
		if s := squashKey(k); s != "" {
			f.fragments = append(f.fragments, s)
		}
	}
	for _, p := range patterns {
		if p != nil {
			f.patterns = append(f.patterns, p)
		}
	}
	return f
}

// squashKey lowercases the key and drops everything that is not a letter or
// a digit, so "X-Api-Key", "api_key" and "apiKey" all become "apikey".
func squashKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// keyWords splits a key into lowercase words on separators and on camelCase
// boundaries: "cardPin" and "card_pin" both yield ["card", "pin"].
func keyWords(key string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	var prev rune
	for _, r := range key {
		lowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
		if lowerOrDigit && r >= 'A' && r <= 'Z' {
			flush()
		}
		prev = r
		for _, lr := range strings.ToLower(string(r)) {
			if (lr >= 'a' && lr <= 'z') || (lr >= '0' && lr <= '9') {
				cur.WriteRune(lr)
			} else {
				flush()
			}
		}
	}
	flush()
	return words
}

func (f *keyFilter) sensitive(key string) bool {
	squashed := squashKey(key)
	for _, fragment := range sensitiveFragments {
		if strings.Contains(squashed, fragment) {
			return true
		}
	}
	for _, word := range keyWords(key) {
		if _, ok := sensitiveWords[word]; ok {
			return true
		}
	}
	if f == nil {
		return false
	}
	for _, fragment := range f.fragments {
		if strings.Contains(squashed, fragment) {
			return true
		}
	}
	for _, p := range f.patterns {
		if p.MatchString(key) {
			return true
		}
	}
	return false
}

// scrub returns a copy that is masked, bounded in size and safe to
// serialize: long strings are cut, large or deeply nested collections are
// trimmed, and anything that is not a JSON primitive becomes a string.
func (f *keyFilter) scrub(value any) (out any) {
	defer func() {
		// A String or MarshalText method of the host application may panic.
		if r := recover(); r != nil {
			out = "[unreadable]"
		}
	}()
	return f.scrubValue(value, 0)
}

func (f *keyFilter) scrubValue(value any, depth int) any {
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		return cleanText(v, maxValueBytes)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		return v
	case float64:
		return finiteOrString(v)
	case float32:
		return finiteOrString(float64(v))
	case []byte:
		return cleanText(string(v), maxValueBytes)
	case map[string]any:
		if depth >= maxDepth {
			return truncated
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		return f.scrubEntries(keys, func(k string) any { return v[k] }, depth)
	case []any:
		if depth >= maxDepth {
			return truncated
		}
		if len(v) > maxItems {
			v = v[:maxItems]
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = f.scrubValue(item, depth+1)
		}
		return out
	case error:
		return cleanText(v.Error(), maxValueBytes)
	case encoding.TextMarshaler:
		if text, err := v.MarshalText(); err == nil {
			return cleanText(string(text), maxValueBytes)
		}
	}
	return f.scrubReflect(value, depth)
}

func (f *keyFilter) scrubReflect(value any, depth int) any {
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface:
		if rv.IsNil() {
			return nil
		}
		return f.scrubValue(rv.Elem().Interface(), depth+1)
	case reflect.Map:
		if depth >= maxDepth {
			return truncated
		}
		values := make(map[string]any, rv.Len())
		keys := make([]string, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := fmt.Sprint(iter.Key().Interface())
			if _, dup := values[k]; !dup {
				keys = append(keys, k)
			}
			values[k] = iter.Value().Interface()
		}
		return f.scrubEntries(keys, func(k string) any { return values[k] }, depth)
	case reflect.Slice, reflect.Array:
		if _, ok := value.(fmt.Stringer); ok && rv.Kind() == reflect.Array {
			break
		}
		if depth >= maxDepth {
			return truncated
		}
		n := rv.Len()
		if n > maxItems {
			n = maxItems
		}
		out := make([]any, n)
		for i := 0; i < n; i++ {
			out[i] = f.scrubValue(rv.Index(i).Interface(), depth+1)
		}
		return out
	case reflect.Struct:
		// Go through JSON so field tags and custom marshalers are honored.
		if raw, err := json.Marshal(value); err == nil {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			var decoded any
			if dec.Decode(&decoded) == nil {
				if _, isStruct := decoded.(map[string]any); isStruct && depth >= maxDepth {
					return truncated
				}
				return f.scrubValue(decoded, depth)
			}
		}
	case reflect.Bool:
		return rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if s, ok := value.(fmt.Stringer); ok {
			return cleanText(s.String(), maxValueBytes)
		}
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if s, ok := value.(fmt.Stringer); ok {
			return cleanText(s.String(), maxValueBytes)
		}
		return rv.Uint()
	case reflect.Float32, reflect.Float64:
		return finiteOrString(rv.Float())
	case reflect.String:
		return cleanText(rv.String(), maxValueBytes)
	}
	// Channels, functions, complex numbers and anything else JSON cannot
	// carry: keep a readable trace of the value instead of failing the batch.
	return cleanText(fmt.Sprint(value), maxValueBytes)
}

// scrubEntries masks or scrubs the first maxItems entries. Keys are sorted
// so the same input always yields the same output.
func (f *keyFilter) scrubEntries(keys []string, get func(string) any, depth int) map[string]any {
	sort.Strings(keys)
	if len(keys) > maxItems {
		keys = keys[:maxItems]
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		clean := cleanText(k, maxKeyBytes)
		if f.sensitive(k) {
			out[clean] = filtered
		} else {
			out[clean] = f.scrubValue(get(k), depth+1)
		}
	}
	return out
}

// NaN and ±Inf cannot be written as JSON numbers.
func finiteOrString(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	return v
}

// fit replaces an object that is still too large once serialized.
func fit(value any) any {
	switch value.(type) {
	case map[string]any, []any:
	default:
		return value
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > maxJSONBytes {
		return map[string]any{"_truncated": true}
	}
	return value
}

func activeKeyFilter() *keyFilter {
	if rt := client().rt.Load(); rt != nil {
		return rt.keys
	}
	return nil
}

// ScrubHash returns a masked, size-bounded copy of value that is safe to
// serialize. Keys are matched by fragment ("current_password", "apiKey") and
// Config.FilterKeys / Config.FilterKeyPatterns of the default client apply.
func ScrubHash(value any) any {
	return activeKeyFilter().scrub(value)
}

// ScrubHeaders masks sensitive request headers the same way ScrubHash does.
func ScrubHeaders(headers map[string]string) map[string]any {
	return scrubHeaders(activeKeyFilter(), headers)
}

func scrubHeaders(f *keyFilter, headers map[string]string) map[string]any {
	in := make(map[string]any, len(headers))
	for k, v := range headers {
		in[k] = v
	}
	out, _ := f.scrub(in).(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	return out
}
