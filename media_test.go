// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

func mediaHandler(data []byte, etag string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "image/webp")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Last-Modified", "Mon, 28 Dec 2026 10:00:00 GMT")
		w.Header().Set("Content-Disposition", "inline; filename*=UTF-8''Caf%C3%A9%20one_thumbnail.webp")
		_, _ = w.Write(data)
	}
}

func readMedia(t *testing.T, m *AssetMedia) []byte {
	t.Helper()
	b, err := io.ReadAll(m.Body)
	m.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOpenOriginal(t *testing.T) {
	data := []byte("original bytes")
	srv, rec := newServer(t, mediaHandler(data, `W/"e-1"`))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xa1}

	m, err := c.OpenOriginal(context.Background(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := readMedia(t, m); !bytes.Equal(got, data) {
		t.Fatalf("body = %q", got)
	}
	if rec.path != "/api/assets/"+id.String()+"/original" || rec.query != "" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}
	if rec.header.Get("If-None-Match") != "" {
		t.Errorf("If-None-Match sent without IfNoneMatch")
	}
	want := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	if m.ETag != `W/"e-1"` || m.ContentType != "image/webp" || m.ContentLength != int64(len(data)) ||
		!m.LastModified.Equal(want) || m.FileName != "Café one_thumbnail.webp" {
		t.Errorf("media = %+v", *m)
	}
}

func TestOpenOriginalOptions(t *testing.T) {
	srv, rec := newServer(t, mediaHandler([]byte("x"), `"e"`))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xa2}
	m, err := c.OpenOriginal(context.Background(), id, &DownloadOptions{
		Edited:         ptrTo(true),
		SharedLinkKey:  "k-1",
		SharedLinkSlug: "my-slug",
		IfNoneMatch:    `"old"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	readMedia(t, m)
	q, _ := url.ParseQuery(rec.query)
	if q.Get("edited") != "true" || q.Get("key") != "k-1" || q.Get("slug") != "my-slug" {
		t.Errorf("query = %s", rec.query)
	}
	if rec.header.Get("If-None-Match") != `"old"` {
		t.Errorf("If-None-Match = %q", rec.header.Get("If-None-Match"))
	}
}

func TestOpenNotModified(t *testing.T) {
	srv, _ := newServer(t, mediaHandler([]byte("x"), `W/"e-2"`))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xa3}
	opts := &DownloadOptions{IfNoneMatch: `W/"e-2"`, OnProgress: func(DownloadProgress) { t.Error("progress on a 304") }}
	for name, open := range map[string]func() (*AssetMedia, error){
		"original":  func() (*AssetMedia, error) { return c.OpenOriginal(context.Background(), id, opts) },
		"thumbnail": func() (*AssetMedia, error) { return c.OpenThumbnail(context.Background(), id, "", opts) },
		"playback":  func() (*AssetMedia, error) { return c.OpenVideoPlayback(context.Background(), id, opts) },
	} {
		m, err := open()
		var nm *NotModifiedError
		if m != nil || !errors.As(err, &nm) || nm.ETag != `W/"e-2"` {
			t.Errorf("%s: media %v, err %v", name, m, err)
		}
	}
}

func TestOpenThumbnail(t *testing.T) {
	srv, rec := newServer(t, mediaHandler([]byte("thumb"), `"t"`))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xa4}

	m, err := c.OpenThumbnail(context.Background(), id, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	readMedia(t, m)
	if rec.path != "/api/assets/"+id.String()+"/thumbnail" || rec.query != "" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}

	m, err = c.OpenThumbnail(context.Background(), id, AssetMediaSizePreview, &DownloadOptions{Edited: ptrTo(false), SharedLinkSlug: "s"})
	if err != nil {
		t.Fatal(err)
	}
	readMedia(t, m)
	q, _ := url.ParseQuery(rec.query)
	if q.Get("size") != "preview" || q.Get("edited") != "false" || q.Get("slug") != "s" || q.Has("key") {
		t.Errorf("query = %s", rec.query)
	}
}

func TestOpenThumbnailFollowsRedirect(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/assets/"+(openapi_types.UUID{0xa5}).String()+"/original" {
			http.Redirect(w, r, "original?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		if r.URL.Query().Get("key") != "k" || r.Header.Get("If-None-Match") != `"x"` {
			http.Error(w, "lost query or header", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("full"))
	})
	c := mustClient(t, srv.URL, testKey)
	m, err := c.OpenThumbnail(context.Background(), openapi_types.UUID{0xa5}, AssetMediaSizeFullsize, &DownloadOptions{SharedLinkKey: "k", IfNoneMatch: `"x"`})
	if err != nil {
		t.Fatal(err)
	}
	if got := readMedia(t, m); string(got) != "full" || m.ContentType != "image/jpeg" {
		t.Fatalf("got %q as %q", got, m.ContentType)
	}
}

func TestOpenVideoPlayback(t *testing.T) {
	data := bytes.Repeat([]byte{7}, 600<<10)
	srv, rec := newServer(t, sizedHandler(data))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xa6}
	var calls []DownloadProgress
	m, err := c.OpenVideoPlayback(context.Background(), id, &DownloadOptions{
		Edited:        ptrTo(true), // ignored
		SharedLinkKey: "k",
		OnProgress:    func(p DownloadProgress) { calls = append(calls, p) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := readMedia(t, m); !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes", len(got))
	}
	if rec.path != "/api/assets/"+id.String()+"/video/playback" || rec.query != "key=k" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}
	if m.ETag != "" || !m.LastModified.IsZero() || m.FileName != "" {
		t.Errorf("media = %+v", *m)
	}
	checkProgress(t, asUpload(calls), int64(len(data)))
}

func TestOpenErrors(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(http.StatusBadRequest, []byte(`{"message":"Not found or no asset.download access","error":"Bad Request","statusCode":400}`)))
	c := mustClient(t, srv.URL, testKey)
	_, err := c.OpenOriginal(context.Background(), openapi_types.UUID{0xa7}, &DownloadOptions{SharedLinkKey: "k"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Message != "Not found or no asset.download access" {
		t.Fatalf("err = %v", err)
	}
	var nm *NotModifiedError
	if errors.As(err, &nm) {
		t.Fatal("a 400 is not NotModifiedError")
	}
}

func TestOpenCallerEditorWins(t *testing.T) {
	srv, rec := newServer(t, mediaHandler([]byte("x"), `"e"`))
	c := mustClient(t, srv.URL, testKey)
	m, err := c.OpenOriginal(context.Background(), openapi_types.UUID{0xa8}, &DownloadOptions{IfNoneMatch: `"a"`},
		func(_ context.Context, req *http.Request) error { req.Header.Set("If-None-Match", `"b"`); return nil })
	if err != nil {
		t.Fatal(err)
	}
	readMedia(t, m)
	if got := rec.header.Get("If-None-Match"); got != `"b"` {
		t.Errorf("If-None-Match = %q", got)
	}
}

func TestDispositionFileName(t *testing.T) {
	for in, want := range map[string]string{
		"":                                                    "",
		"inline; filename*=UTF-8''IMG_0001.HEIC":              "IMG_0001.HEIC",
		"inline; filename*=UTF-8''a%2Fb.jpg":                  "b.jpg",
		`attachment; filename="plain.jpg"`:                    "plain.jpg",
		`inline; filename="dir/evil.jpg"`:                     "evil.jpg",
		"not a disposition;;":                                 "",
		"inline; filename*=UTF-8''IMG%20(1).jpg":              "IMG (1).jpg",
		"inline; filename*=UTF-8''Bob's.jpg":                  "Bob's.jpg",
		"inline; filename*=UTF-8'en'x.jpg":                    "x.jpg",
		"inline; filename*=ISO-8859-1''x.jpg":                 "",
		`inline; filename="f.jpg"; filename*=UTF-8''real.jpg`: "real.jpg",
		"inline; filename*=UTF-8''a%2F":                       "",
		"inline; filename*=UTF-8''..":                         "",
		"inline":                                              "",
	} {
		if got := dispositionFileName(in); got != want {
			t.Errorf("dispositionFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func ptrTo[T any](v T) *T { return &v }
