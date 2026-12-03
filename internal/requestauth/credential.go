// Package requestauth defines one interpretation of gateway credentials.
package requestauth

import (
	"net/http"
	"net/url"
	"strings"
)

func single(h http.Header, name string) (string, bool, bool) {
	var values []string
	for k, v := range h {
		if strings.EqualFold(k, name) {
			values = append(values, v...)
			if len(v) == 0 {
				return "", true, false
			}
		}
	}
	if len(values) == 0 {
		return "", false, true
	}
	if len(values) != 1 || !valid(values[0]) {
		return "", true, false
	}
	return values[0], true, true
}
func valid(s string) bool {
	if s == "" || len(s) > 8192 {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 || r == ',' {
			return false
		}
	}
	return true
}

// Credential rejects repeated fields even when values are identical. Distinct
// supported sources may agree, but cannot disagree. Admin accepts Bearer only.
func Credential(r *http.Request, apiKeys, queryKey bool) (string, bool) {
	key := ""
	merge := func(v string) bool {
		if !valid(v) || key != "" && key != v {
			return false
		}
		key = v
		return true
	}
	// Bearer contains one required separating space, so read it independently.
	var auth []string
	for k, v := range r.Header {
		if strings.EqualFold(k, "Authorization") {
			if len(v) == 0 {
				return "", false
			}
			auth = append(auth, v...)
		}
	}
	if len(auth) > 1 {
		return "", false
	}
	if len(auth) == 1 {
		if !strings.HasPrefix(auth[0], "Bearer ") || !merge(strings.TrimPrefix(auth[0], "Bearer ")) {
			return "", false
		}
	}
	for _, name := range []string{"x-api-key", "x-goog-api-key"} {
		v, present, ok := single(r.Header, name)
		if !ok || present && (!apiKeys || !merge(v)) {
			return "", false
		}
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", false
	}
	if values, present := q["key"]; present {
		if !queryKey || len(values) != 1 || !merge(values[0]) {
			return "", false
		}
	}
	return key, key != ""
}
