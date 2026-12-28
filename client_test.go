// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"
)

const testKey = "test-api-key-123"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixtureNoT(name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}
	return b
}

// recorder is a fake Immich server that remembers the last request.
type recorder struct {
	mu      sync.Mutex
	method  string
	path    string
	query   string
	header  http.Header
	body    []byte
	handler func(w http.ResponseWriter, r *http.Request)
}

func newServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *recorder) {
	t.Helper()
	rec := &recorder{handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.method, rec.path, rec.query, rec.header, rec.body = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body
		rec.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		rec.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// newServerNoRead is a fake server whose handler answers without reading the
// request body.
func newServerNoRead(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func jsonHandler(status int, body []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

func mustClient(t *testing.T, url, key string, opts ...Option) *Client {
	t.Helper()
	c, err := NewClient(url, key, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNormalizeBaseURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"https://photos.example.com", "https://photos.example.com/api"},
		{"https://photos.example.com/", "https://photos.example.com/api"},
		{"https://photos.example.com/api", "https://photos.example.com/api"},
		{"https://photos.example.com/api/", "https://photos.example.com/api"},
		{"  http://10.0.0.5:2283  ", "http://10.0.0.5:2283/api"},
		{"https://example.com/immich", "https://example.com/immich/api"},
		{"https://example.com/immich/api//", "https://example.com/immich/api"},
	}
	for _, tt := range tests {
		u, err := normalizeBaseURL(tt.in)
		if err != nil {
			t.Errorf("normalizeBaseURL(%q): %v", tt.in, err)
			continue
		}
		if got := u.String(); got != tt.want {
			t.Errorf("normalizeBaseURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestNewClientErrors(t *testing.T) {
	for _, in := range []string{"", "photos.example.com", "ftp://example.com", "https://", "https://example.com/?a=b", "http://exa mple.com"} {
		if _, err := NewClient(in, testKey); err == nil {
			t.Errorf("NewClient(%q) succeeded, want error", in)
		}
	}
	if _, err := NewClient("https://example.com", testKey, WithAccessToken("tok")); err == nil {
		t.Error("NewClient with API key and access token succeeded, want error")
	}
}

func TestBaseURL(t *testing.T) {
	c := mustClient(t, "https://photos.example.com/", "")
	if got := c.BaseURL(); got != "https://photos.example.com/api" {
		t.Errorf("BaseURL() = %q", got)
	}
}

func TestAPIKeyAndUserAgent(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	c := mustClient(t, srv.URL, testKey)

	resp, err := c.PingServerWithResponse(context.Background())
	if err := CheckResponse(resp, err); err != nil {
		t.Fatal(err)
	}
	if resp.JSON200 == nil || resp.JSON200.Res != "pong" {
		t.Fatalf("JSON200 = %+v", resp.JSON200)
	}
	if rec.method != http.MethodGet || rec.path != "/api/server/ping" {
		t.Errorf("request = %s %s", rec.method, rec.path)
	}
	if got := rec.header.Get("x-api-key"); got != testKey {
		t.Errorf("x-api-key = %q", got)
	}
	if got := rec.header.Get("Authorization"); got != "" {
		t.Errorf("Authorization = %q, want none", got)
	}
	if got := rec.header.Get("User-Agent"); got != "immich-sdk-go/devel" {
		t.Errorf("User-Agent = %q", got)
	}
}

func TestAccessToken(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	c := mustClient(t, srv.URL+"/api", "", WithAccessToken("session-token"))
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if got := rec.header.Get("Authorization"); got != "Bearer session-token" {
		t.Errorf("Authorization = %q", got)
	}
	if got := rec.header.Get("x-api-key"); got != "" {
		t.Errorf("x-api-key = %q, want none", got)
	}
}

func TestNoCredentials(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	c := mustClient(t, srv.URL, "")
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if rec.header.Get("x-api-key") != "" || rec.header.Get("Authorization") != "" {
		t.Errorf("credentials sent: %v", rec.header)
	}
}

func TestRedirectToOtherHostDropsKey(t *testing.T) {
	other, otherRec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/server/ping", http.StatusFound)
	})
	c := mustClient(t, srv.URL, testKey)
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if otherRec.path != "/api/server/ping" {
		t.Fatalf("redirect target not reached, path %q", otherRec.path)
	}
	if got := otherRec.header.Get("x-api-key"); got != "" {
		t.Errorf("x-api-key forwarded to another host: %q", got)
	}
	if !strings.HasPrefix(otherRec.header.Get("User-Agent"), "immich-sdk-go/") {
		t.Errorf("User-Agent on redirect = %q", otherRec.header.Get("User-Agent"))
	}
}

func TestRedirectSameHostKeepsKey(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		keys = append(keys, r.Header.Get("x-api-key"))
		mu.Unlock()
		if r.URL.Path == "/api/server/ping" {
			http.Redirect(w, r, "/api/server/ping2", http.StatusTemporaryRedirect)
			return
		}
		jsonHandler(200, []byte(`{"res":"pong"}`))(w, r)
	}))
	defer srv.Close()
	c := mustClient(t, srv.URL, testKey)
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != testKey || keys[1] != testKey {
		t.Errorf("x-api-key per hop = %q", keys)
	}
}

func TestSameServer(t *testing.T) {
	tests := []struct {
		server, target string
		want           bool
	}{
		{"https://photos.example.com/api", "https://photos.example.com/api/x", true},
		{"https://photos.example.com/api", "https://PHOTOS.example.com:443/api", true},
		{"http://photos.example.com/api", "https://photos.example.com/api", true},
		{"http://photos.example.com:80/api", "https://photos.example.com/api", true},
		{"http://photos.example.com:2283/api", "https://photos.example.com:2283/api", true},
		{"http://photos.example.com:2283/api", "https://photos.example.com/api", false},
		{"https://photos.example.com/api", "http://photos.example.com/api", false},
		{"https://photos.example.com:8443/api", "https://photos.example.com/api", false},
		{"https://photos.example.com/api", "https://evil.example.com/api", false},
		{"https://photos.example.com/api", "https://photos.example.com.evil.test/api", false},
	}
	for _, tt := range tests {
		s, _ := url.Parse(tt.server)
		u, _ := url.Parse(tt.target)
		if got := sameServer(s, u); got != tt.want {
			t.Errorf("sameServer(%s, %s) = %v, want %v", tt.server, tt.target, got, tt.want)
		}
	}
}

type captureRT struct{ last *http.Request }

func (c *captureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.last = r
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func TestTransportUpgradeKeepsCredentials(t *testing.T) {
	rt := &captureRT{}
	c := mustClient(t, "http://photos.example.com", testKey, WithClient(&http.Client{Transport: rt}),
		WithRequestEditor(func(ctx context.Context, req *http.Request) error {
			req.Header.Set("X-Trace", "abc")
			return nil
		}))
	tr := c.ClientInterface.(*RawClient).Client.(redactingDoer).hc.Transport
	for _, tt := range []struct {
		url  string
		want bool
	}{
		{"https://photos.example.com/api/server/ping", true},
		{"http://photos.example.com/api/server/ping", true},
		{"https://photos.example.com:8443/api/server/ping", false},
		{"https://cdn.example.com/x", false},
	} {
		req, _ := http.NewRequest(http.MethodGet, tt.url, nil)
		if _, err := tr.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		gotKey := rt.last.Header.Get("x-api-key") == testKey
		gotTrace := rt.last.Header.Get("X-Trace") == "abc"
		if gotKey != tt.want || gotTrace != tt.want {
			t.Errorf("%s: key %v, editor %v, want %v", tt.url, gotKey, gotTrace, tt.want)
		}
		if req.Header.Get("x-api-key") != "" {
			t.Errorf("%s: caller's request was modified", tt.url)
		}
	}
}

func TestRequestEditorError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	c := mustClient(t, srv.URL, testKey, WithRequestEditor(func(ctx context.Context, req *http.Request) error {
		return errors.New("no thanks")
	}))
	if _, err := c.PingServerWithResponse(context.Background()); err == nil || !strings.Contains(err.Error(), "no thanks") {
		t.Errorf("err = %v", err)
	}
}

func TestRedirectToOtherHostDropsEditorHeaders(t *testing.T) {
	other, otherRec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/server/ping", http.StatusFound)
	})
	c := mustClient(t, srv.URL, testKey, WithRequestEditor(func(ctx context.Context, req *http.Request) error {
		req.Header.Set("X-Trace", "abc")
		return nil
	}))
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if rec.header.Get("X-Trace") != "abc" {
		t.Error("editor header missing on the server itself")
	}
	if got := otherRec.header.Get("X-Trace"); got != "" {
		t.Errorf("editor header forwarded to another host: %q", got)
	}
}

func TestOptions(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	base := &http.Client{Timeout: 5 * time.Second}
	c := mustClient(t, srv.URL, testKey,
		WithClient(base),
		WithUserAgent("my-tool/1.0"),
		WithRequestEditor(func(ctx context.Context, req *http.Request) error {
			req.Header.Set("X-Trace", "abc")
			return nil
		}),
	)
	if err := CheckResponse(c.PingServerWithResponse(context.Background())); err != nil {
		t.Fatal(err)
	}
	if base.Transport != nil {
		t.Error("WithClient: caller's http.Client was modified")
	}
	if got := rec.header.Get("User-Agent"); got != "my-tool/1.0" {
		t.Errorf("User-Agent = %q", got)
	}
	if got := rec.header.Get("X-Trace"); got != "abc" {
		t.Errorf("X-Trace = %q", got)
	}
	if got := rec.header.Get("x-api-key"); got != testKey {
		t.Errorf("x-api-key = %q", got)
	}
}

func TestExplicitHeadersWin(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "ping.json")))
	c := mustClient(t, srv.URL, testKey)
	_, err := c.PingServerWithResponse(context.Background(), func(ctx context.Context, req *http.Request) error {
		req.Header.Set("x-api-key", "other-key")
		req.Header.Set("User-Agent", "custom")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.header.Get("x-api-key") != "other-key" || rec.header.Get("User-Agent") != "custom" {
		t.Errorf("headers = %v", rec.header)
	}
}

func TestGetAllAlbums(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "albums.json")))
	c := mustClient(t, srv.URL, testKey)
	shared := true
	resp, err := c.GetAllAlbumsWithResponse(context.Background(), &GetAllAlbumsParams{IsShared: &shared})
	if err := CheckResponse(resp, err); err != nil {
		t.Fatal(err)
	}
	if rec.path != "/api/albums" || rec.query != "isShared=true" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}
	albums := *resp.JSON200
	if len(albums) != 2 {
		t.Fatalf("got %d albums", len(albums))
	}
	a := albums[0]
	if a.AlbumName != "Trip to the coast" || a.AssetCount != 42 || !a.Shared {
		t.Errorf("album 0 = %+v", a)
	}
	if a.AlbumUsers[0].Role != AlbumUserRoleEditor || a.AlbumUsers[0].User.Email != "friend@example.com" {
		t.Errorf("album users = %+v", a.AlbumUsers)
	}
	if a.Order == nil || *a.Order != AssetOrderDesc {
		t.Errorf("order = %v", a.Order)
	}
	if !albums[1].Description.IsNull() || !albums[1].AlbumThumbnailAssetId.IsNull() {
		t.Errorf("album 1 nullable fields not null: %+v", albums[1])
	}
}

func TestSearchSmartOmitsUnsetNullables(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "search.json")))
	c := mustClient(t, srv.URL, testKey)
	query := "dog on the beach"
	size := 10
	resp, err := c.SearchSmartWithResponse(context.Background(), SmartSearchDto{
		Query: &query,
		Size:  &size,
		City:  nullable.NewNullableWithValue("Cannon Beach"),
		Make:  nullable.NewNullNullable[string](),
	})
	if err := CheckResponse(resp, err); err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodPost || rec.path != "/api/search/smart" {
		t.Errorf("request = %s %s", rec.method, rec.path)
	}
	var sent map[string]any
	if err := json.Unmarshal(rec.body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["query"] != query || sent["size"] != float64(10) || sent["city"] != "Cannon Beach" {
		t.Errorf("body = %s", rec.body)
	}
	if v, ok := sent["make"]; !ok || v != nil {
		t.Errorf("make should be sent as null, body = %s", rec.body)
	}
	for _, k := range []string{"country", "model", "lensModel", "rating", "tagIds", "state"} {
		if _, ok := sent[k]; ok {
			t.Errorf("unset field %q was sent: %s", k, rec.body)
		}
	}

	items := resp.JSON200.Assets.Items
	if resp.JSON200.Assets.Count != 1 || len(items) != 1 {
		t.Fatalf("assets = %+v", resp.JSON200.Assets)
	}
	a := items[0]
	if a.Type != AssetTypeEnumIMAGE || a.Visibility != AssetVisibilityTimeline || !a.IsFavorite {
		t.Errorf("asset = %+v", a)
	}
	if w, err := a.Width.Get(); err != nil || w != 4032 {
		t.Errorf("width = %v, %v", w, err)
	}
	if !a.Duration.IsNull() {
		t.Error("duration should be null")
	}
	if a.ExifInfo == nil {
		t.Fatal("exifInfo missing")
	}
	if city, _ := a.ExifInfo.City.Get(); city != "Cannon Beach" {
		t.Errorf("city = %q", city)
	}
}

func TestSearchMetadata(t *testing.T) {
	srv, rec := newServer(t, jsonHandler(200, fixture(t, "search.json")))
	c := mustClient(t, srv.URL, testKey)
	fav := true
	typ := AssetTypeEnumIMAGE
	resp, err := c.SearchAssetsWithResponse(context.Background(), nil, MetadataSearchDto{IsFavorite: &fav, Type: &typ})
	if err := CheckResponse(resp, err); err != nil {
		t.Fatal(err)
	}
	if rec.path != "/api/search/metadata" {
		t.Errorf("path = %s", rec.path)
	}
	if got := string(rec.body); got != `{"isFavorite":true,"type":"IMAGE"}` {
		t.Errorf("body = %s", got)
	}
	if resp.JSON200.Assets.Items[0].OriginalFileName != "PXL_20260502_093000.jpg" {
		t.Errorf("items = %+v", resp.JSON200.Assets.Items)
	}
}

func TestSDKVersionInTests(t *testing.T) {
	if got := sdkVersion(); got != "devel" {
		t.Errorf("sdkVersion() = %q, want devel", got)
	}
}

func TestVersionFrom(t *testing.T) {
	dep := func(path, version string, replaced bool) *debug.Module {
		m := &debug.Module{Path: path, Version: version}
		if replaced {
			m.Replace = &debug.Module{Path: "../immich-sdk-go"}
		}
		return m
	}
	tests := []struct {
		name string
		bi   debug.BuildInfo
		want string
	}{
		{"dependency", debug.BuildInfo{Main: debug.Module{Path: "example.com/app"}, Deps: []*debug.Module{dep("other/mod", "v1.0.0", false), dep(modulePath, "v0.3.1", false)}}, "0.3.1"},
		{"replaced", debug.BuildInfo{Main: debug.Module{Path: "example.com/app"}, Deps: []*debug.Module{dep(modulePath, "v0.3.1", true)}}, "devel"},
		{"main module tagged", debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.2.0"}}, "0.2.0"},
		{"main module checkout", debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "(devel)"}}, "devel"},
		{"not found", debug.BuildInfo{Main: debug.Module{Path: "example.com/app"}}, "devel"},
	}
	for _, tt := range tests {
		if got := versionFrom(&tt.bi); got != tt.want {
			t.Errorf("%s: versionFrom = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestImmichVersion(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("spec", "IMMICH_VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(b)); got != ImmichVersion {
		t.Errorf("ImmichVersion = %q, spec/IMMICH_VERSION = %q; run go generate", ImmichVersion, got)
	}
}
