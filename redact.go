// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"net/http"
	"net/url"
	"strings"
)

// redactedParams are query parameters that grant access on their own: a
// shared link's key and slug.
var redactedParams = []string{"key", "slug"}

// redactingDoer sends requests with hc and hides shared link credentials in
// the URL that http.Client puts in its errors, so logging a failed call
// doesn't print the link key.
type redactingDoer struct{ hc *http.Client }

func (d redactingDoer) Do(req *http.Request) (*http.Response, error) {
	resp, err := d.hc.Do(req)
	return resp, redactURLError(err)
}

// redactURLError returns err with the key and slug query values in a
// *url.Error's URL replaced by "REDACTED". Only the URL field is rewritten,
// not the wrapped error. Other errors are returned as is.
func redactURLError(err error) error {
	ue, ok := err.(*url.Error)
	if !ok {
		return err
	}
	if red := redactQuery(ue.URL); red != ue.URL {
		cp := *ue
		cp.URL = red
		return &cp
	}
	return err
}

// redactQuery replaces the values of redactedParams in raw's query string,
// keeping everything else as it was.
func redactQuery(raw string) string {
	base, query, ok := strings.Cut(raw, "?")
	if !ok {
		return raw
	}
	query, frag, hasFrag := strings.Cut(query, "#")
	parts := strings.Split(query, "&")
	changed := false
	for i, p := range parts {
		name, _, _ := strings.Cut(p, "=")
		if n, err := url.QueryUnescape(name); err == nil {
			name = n
		}
		// Exact match: Immich's parameter names are case sensitive.
		for _, r := range redactedParams {
			if name == r {
				parts[i] = r + "=REDACTED"
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	out := base + "?" + strings.Join(parts, "&")
	if hasFrag {
		out += "#" + frag
	}
	return out
}
