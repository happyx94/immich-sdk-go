// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"errors"
	"fmt"
	"net"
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
// LoginWithResponse. Pass an empty apiKey to NewClient when using this.
func WithAccessToken(token string) Option {
	return func(cfg *config) { cfg.accessToken = token }
}

// WithUserAgent replaces the default User-Agent ("immich-sdk-go/<version>").
func WithUserAgent(ua string) Option {
	return func(cfg *config) { cfg.userAgent = ua }
}

// WithRequestEditor adds a function that can change every request before it
// is sent, for example to add a header.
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
// Credentials are only added to requests for baseURL's scheme, host and
// port, so a redirect to another host does not carry them.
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
		scheme:    u.Scheme,
		hostPort:  hostPort(u),
		userAgent: cfg.userAgent,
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

	gopts := []ClientOption{WithHTTPClient(hc)}
	for _, fn := range cfg.editors {
		gopts = append(gopts, WithRequestEditorFn(fn))
	}
	cwr, err := NewClientWithResponses(u.String(), gopts...)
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
	if err != nil {
		return nil, fmt.Errorf("immich: invalid base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("immich: base URL %q must start with http:// or https://", raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("immich: base URL %q has no host", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("immich: base URL %q must not have a query or fragment", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path += "/api"
	}
	return u, nil
}

// hostPort returns u's host and port, with the scheme's default port filled in.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// transport sets the User-Agent on every request and the auth header on
// requests to the configured server. It runs for each redirect hop too, and
// because it works on a copy of the request, http.Client never sees the auth
// header and cannot forward it to another host.
type transport struct {
	base       http.RoundTripper
	scheme     string
	hostPort   string
	authHeader string
	authValue  string
	userAgent  string
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	setUA := req.Header.Get("User-Agent") == ""
	setAuth := t.authHeader != "" && req.Header.Get(t.authHeader) == "" &&
		req.URL.Scheme == t.scheme && hostPort(req.URL) == t.hostPort
	if !setUA && !setAuth {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	if setUA {
		r.Header.Set("User-Agent", t.userAgent)
	}
	if setAuth {
		r.Header.Set(t.authHeader, t.authValue)
	}
	return t.base.RoundTrip(r)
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
