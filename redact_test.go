// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

func TestRedactQuery(t *testing.T) {
	cases := map[string]string{
		"http://h/api/assets/a/original?key=s3cret":                 "http://h/api/assets/a/original?key=REDACTED",
		"http://h/api/assets/a/thumbnail?size=preview&slug=my-trip": "http://h/api/assets/a/thumbnail?size=preview&slug=REDACTED",
		"http://h/x?edited=true&key=a%26b&k=1#f":                    "http://h/x?edited=true&key=REDACTED&k=1#f",
		"http://h/x?%6Bey=s3cret":                                   "http://h/x?key=REDACTED",
		"http://h/x?keys=1&monkey=2":                                "http://h/x?keys=1&monkey=2",
		"http://h/x":                                                "http://h/x",
	}
	for in, want := range cases {
		if got := redactQuery(in); got != want {
			t.Errorf("redactQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactURLErrorKeepsOtherErrors(t *testing.T) {
	plain := errors.New("x")
	if redactURLError(plain) != plain || redactURLError(nil) != nil {
		t.Fatal("non-url errors must pass through")
	}
	ue := &url.Error{Op: "Get", URL: "http://h/x?size=preview", Err: context.Canceled}
	if redactURLError(ue) != ue {
		t.Fatal("an error without a key should be returned as is")
	}
	red := redactURLError(&url.Error{Op: "Get", URL: "http://h/x?key=s3cret", Err: context.Canceled})
	if !errors.Is(red, context.Canceled) || strings.Contains(red.Error(), "s3cret") {
		t.Fatalf("got %v", red)
	}
}

// A transport error from a shared link call must not print the link key.
func TestTransportErrorHidesSharedLinkKey(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close() // nothing listens there now, so every request fails to connect

	c, err := NewClient(base, "")
	if err != nil {
		t.Fatal(err)
	}
	id := openapi_types.UUID{0xb1}
	const secret = "s3cret-link-key"
	ctx := context.Background()
	_, err1 := c.OpenOriginal(ctx, id, &DownloadOptions{SharedLinkKey: secret})
	_, err2 := c.OpenThumbnail(ctx, id, AssetMediaSizePreview, &DownloadOptions{SharedLinkSlug: secret})
	_, err3 := c.ResumableDownload(ctx, id, filepath.Join(t.TempDir(), "f"), &ResumableDownloadOptions{SharedLinkKey: secret})
	for i, err := range []error{err1, err2, err3} {
		if err == nil {
			t.Fatalf("call %d: expected a connection error", i+1)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("call %d: error shows the key: %v", i+1, err)
		}
		if !strings.Contains(err.Error(), "=REDACTED") {
			t.Errorf("call %d: error should name the redacted parameter: %v", i+1, err)
		}
		var ue *url.Error
		if !errors.As(err, &ue) {
			t.Errorf("call %d: want a *url.Error inside, got %T", i+1, err)
		}
	}
}
