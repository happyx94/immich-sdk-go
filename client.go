// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"errors"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

const modulePath = "github.com/happyx94/immich-sdk-go"

// UUID is the type of every Immich id. It is github.com/google/uuid.UUID, so
// uuid.Parse and uuid.MustParse work for building one.
type UUID = openapi_types.UUID

// Client is an Immich API client. It embeds the generated
// [ClientWithResponses], so every API operation is a method on it, in two
// forms: c.GetAssetInfoWithResponse decodes the response, c.GetAssetInfo
// returns the raw *http.Response.
//
// A Client is safe for concurrent use.
type Client struct {
	*ClientWithResponses

	baseURL string
}

// Option configures [NewClient].
type Option func(*config)

type config struct {
	httpClient  *http.Client
	accessToken string
	userAgent   string
	editors     []RequestEditorFn
}

// WithClient sets the *http.Client used for requests, for timeouts, proxies
// or custom TLS. It is not modified; NewClient uses a copy with its own
// transport wrapper. The default is a client with no timeout, so set one or
// pass a context with a deadline.
func WithClient(c *http.Client) Option {
	return func(cfg *config) { cfg.httpClient = c }
}

// WithAccessToken authenticates with a session token, sent as
// "Authorization: Bearer <token>", instead of an API key. Get a token from
// LoginWithResponse. The apiKey passed to NewClient must be empty.
func WithAccessToken(token string) Option {
	return func(cfg *config) { cfg.accessToken = token }
}

// WithUserAgent replaces the default User-Agent ("immich-sdk-go/<version>").
func WithUserAgent(ua string) Option {
	return func(cfg *config) { cfg.userAgent = ua }
}

// WithRequestEditor adds a function that can change every request to the
// server before it is sent, for example to add a header. Like credentials, it
// only runs for requests to the server itself, including redirect hops there,
// not for a redirect to another host.
//
// Editors passed to a single call (the reqEditors argument of the generated
// methods) are different: they change the request once, before it is sent,
// and net/http's redirect rules decide which headers follow a redirect.
func WithRequestEditor(fn RequestEditorFn) Option {
	return func(cfg *config) { cfg.editors = append(cfg.editors, fn) }
}

// NewClient returns a client for the Immich server at baseURL.
//
// baseURL is the server's address, with or without the "/api" suffix:
// "https://photos.example.com" and "https://photos.example.com/api/" are the
// same. apiKey is sent in the x-api-key header; create one in the web UI
// under Account Settings, API Keys. An empty apiKey (and no
// [WithAccessToken]) makes a client for the public endpoints only.
//
// Credentials are only added to requests for baseURL's host and port, so a
// redirect to another host does not carry them. A redirect from http to https
// on the same host (port 80 to 443, or the same explicit port) keeps them;
// https to http never does.
func NewClient(baseURL, apiKey string, opts ...Option) (*Client, error) {
	u, err := normalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	if apiKey != "" && cfg.accessToken != "" {
		return nil, errors.New("immich: use either an API key or an access token, not both")
	}

	t := &transport{
		server:    u,
		userAgent: cfg.userAgent,
		editors:   cfg.editors,
	}
	if t.userAgent == "" {
		t.userAgent = "immich-sdk-go/" + sdkVersion()
	}
	switch {
	case apiKey != "":
		t.authHeader, t.authValue = "X-Api-Key", apiKey
	case cfg.accessToken != "":
		t.authHeader, t.authValue = "Authorization", "Bearer "+cfg.accessToken
	}

	hc := &http.Client{}
	if cfg.httpClient != nil {
		cp := *cfg.httpClient
		hc = &cp
	}
	t.base = hc.Transport
	if t.base == nil {
		t.base = http.DefaultTransport
	}
	hc.Transport = t

	cwr, err := NewClientWithResponses(u.String(), WithHTTPClient(redactingDoer{hc}))
	if err != nil {
		return nil, err
	}
	return &Client{ClientWithResponses: cwr, baseURL: u.String()}, nil
}

// BaseURL returns the API base URL the client sends requests to, always
// ending in "/api".
func (c *Client) BaseURL() string { return c.baseURL }

func normalizeBaseURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	// None of these errors show the URL: it can hold a password, and a malformed one keeps it where Redacted
	// can't find it.
	if err != nil {
		return nil, errors.New("immich: invalid base URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("immich: base URL must start with http:// or https://")
	}
	if u.Host == "" {
		return nil, errors.New("immich: base URL has no host")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("immich: base URL must not have a query or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path += "/api"
	}
	return u, nil
}

// port returns u's port, or the scheme's default port.
func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// sameServer reports whether a request to u may carry the credentials meant
// for server: same host, and the same scheme and port, or an http to https
// upgrade (80 to 443, or the same explicit port).
func sameServer(server, u *url.URL) bool {
	if !strings.EqualFold(server.Hostname(), u.Hostname()) {
		return false
	}
	sp, up := port(server), port(u)
	switch {
	case server.Scheme == u.Scheme:
		return sp == up
	case server.Scheme == "http" && u.Scheme == "https":
		return sp == up || (sp == "80" && up == "443")
	}
	return false
}

// transport sets the User-Agent on every request, and the auth header and
// WithRequestEditor edits on requests to the configured server. It runs for
// each redirect hop too, and because it works on a copy of the request,
// http.Client never sees those headers and cannot forward them to another
// host.
type transport struct {
	base       http.RoundTripper
	server     *url.URL
	authHeader string
	authValue  string
	userAgent  string
	editors    []RequestEditorFn
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	same := sameServer(t.server, req.URL)
	setUA := req.Header.Get("User-Agent") == ""
	setAuth := same && t.authHeader != "" && req.Header.Get(t.authHeader) == ""
	edit := same && len(t.editors) > 0
	if !setUA && !setAuth && !edit {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	if setUA {
		r.Header.Set("User-Agent", t.userAgent)
	}
	if setAuth {
		r.Header.Set(t.authHeader, t.authValue)
	}
	if edit {
		for _, fn := range t.editors {
			if err := fn(r.Context(), r); err != nil {
				closeBody(req)
				return nil, err
			}
		}
	}
	return t.base.RoundTrip(r)
}

// closeBody closes the request body, as a RoundTripper must even on error.
func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

// sdkVersion reports this module's version from the build info, or "devel"
// when built from a checkout.
func sdkVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "devel"
	}
	return versionFrom(bi)
}

func versionFrom(bi *debug.BuildInfo) string {
	if bi.Main.Path == modulePath && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			if d.Replace != nil {
				return "devel"
			}
			return strings.TrimPrefix(d.Version, "v")
		}
	}
	return "devel"
}
