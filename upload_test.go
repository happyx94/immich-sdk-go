// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

type uploadSeen struct {
	fields   map[string]string
	filename string
	data     []byte
	checksum string
}

func parseUpload(t *testing.T, r *http.Request) uploadSeen {
	t.Helper()
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		t.Fatalf("Content-Type = %q", r.Header.Get("Content-Type"))
	}
	seen := uploadSeen{fields: map[string]string{}, checksum: r.Header.Get("x-immich-checksum")}
	mr := multipart.NewReader(r.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		if p.FormName() == "assetData" {
			seen.filename, seen.data = p.FileName(), b
		} else {
			seen.fields[p.FormName()] = string(b)
		}
	}
	return seen
}

func TestUpload(t *testing.T) {
	var seen uploadSeen
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = parseUpload(t, r)
		jsonHandler(201, fixture(t, "upload_created.json"))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)
	created := time.Date(2026, 5, 2, 9, 30, 0, 123e6, time.FixedZone("PDT", -7*3600))
	live := openapi_types.UUID{1, 2, 3}
	res, err := c.Upload(context.Background(), UploadRequest{
		Data:             strings.NewReader("jpeg bytes"),
		Filename:         `IMG "1".jpg`,
		FileCreatedAt:    created,
		FileModifiedAt:   created.Add(time.Hour),
		Checksum:         "abc123",
		IsFavorite:       true,
		Visibility:       AssetVisibilityArchive,
		Duration:         1500 * time.Millisecond,
		LivePhotoVideoID: &live,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != AssetMediaStatusCreated || res.Id.String() != "b7a1c0de-3c4e-4f1a-9d2b-6e5f4a3b2c1d" {
		t.Errorf("result = %+v", res)
	}
	if rec.method != http.MethodPost || rec.path != "/api/assets" {
		t.Errorf("request = %s %s", rec.method, rec.path)
	}
	if rec.header.Get("x-api-key") != testKey {
		t.Error("x-api-key missing on upload")
	}
	want := map[string]string{
		"fileCreatedAt":    "2026-05-02T16:30:00.123Z",
		"fileModifiedAt":   "2026-05-02T17:30:00.123Z",
		"isFavorite":       "true",
		"visibility":       "archive",
		"duration":         "1500",
		"livePhotoVideoId": live.String(),
	}
	for k, v := range want {
		if seen.fields[k] != v {
			t.Errorf("field %s = %q, want %q", k, seen.fields[k], v)
		}
	}
	if len(seen.fields) != len(want) {
		t.Errorf("fields = %v", seen.fields)
	}
	if seen.filename != `IMG "1".jpg` || string(seen.data) != "jpeg bytes" || seen.checksum != "abc123" {
		t.Errorf("file part = %q %q, checksum %q", seen.filename, seen.data, seen.checksum)
	}
}

func TestUploadDefaults(t *testing.T) {
	var seen uploadSeen
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = parseUpload(t, r)
		jsonHandler(201, fixture(t, "upload_created.json"))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)
	before := time.Now().UTC().Add(-time.Second)
	if _, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x"), Filename: "a.png"}); err != nil {
		t.Fatal(err)
	}
	if len(seen.fields) != 2 {
		t.Errorf("fields = %v, want only the two dates", seen.fields)
	}
	ts, err := time.Parse(time.RFC3339, seen.fields["fileCreatedAt"])
	if err != nil || ts.Before(before) {
		t.Errorf("fileCreatedAt = %q", seen.fields["fileCreatedAt"])
	}
	if seen.checksum != "" {
		t.Errorf("checksum header sent without a checksum: %q", seen.checksum)
	}
}

func TestUploadDuplicate(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(200, fixture(t, "upload_duplicate.json")))
	c := mustClient(t, srv.URL, testKey)
	res, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x"), Filename: "a.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != AssetMediaStatusDuplicate {
		t.Errorf("status = %q", res.Status)
	}
}

func TestUploadErrors(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(400, fixture(t, "error_validation.json")))
	c := mustClient(t, srv.URL, testKey)
	_, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x"), Filename: "a.jpg"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.Upload(context.Background(), UploadRequest{Filename: "a.jpg"}); err == nil {
		t.Error("nil Data accepted")
	}
	if _, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x")}); err == nil {
		t.Error("empty Filename accepted")
	}
}

func TestUploadBadJSON(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(201, []byte("not json")))
	c := mustClient(t, srv.URL, testKey)
	if _, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x"), Filename: "a.jpg"}); err == nil {
		t.Error("want decode error")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("disk on fire") }

func TestUploadReaderError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(201, fixture(t, "upload_created.json")))
	c := mustClient(t, srv.URL, testKey)
	_, err := c.Upload(context.Background(), UploadRequest{Data: failingReader{}, Filename: "a.jpg"})
	if err == nil || !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("err = %v", err)
	}
}

func TestUploadFile(t *testing.T) {
	content := bytes.Repeat([]byte("immich"), 1000)
	path := filepath.Join(t.TempDir(), "PXL_0001.jpg")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2025, 12, 24, 18, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	var seen uploadSeen
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = parseUpload(t, r)
		jsonHandler(201, fixture(t, "upload_created.json"))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)
	if _, err := c.UploadFile(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(content)
	if seen.checksum != hex.EncodeToString(sum[:]) {
		t.Errorf("checksum = %q", seen.checksum)
	}
	if !bytes.Equal(seen.data, content) || seen.filename != "PXL_0001.jpg" {
		t.Errorf("file part: %d bytes, name %q", len(seen.data), seen.filename)
	}
	if seen.fields["fileCreatedAt"] != "2025-12-24T18:00:00.000Z" || seen.fields["fileModifiedAt"] != "2025-12-24T18:00:00.000Z" {
		t.Errorf("dates = %v", seen.fields)
	}

	if _, err := c.UploadFile(context.Background(), filepath.Join(t.TempDir(), "missing.jpg")); err == nil {
		t.Error("missing file accepted")
	}
	if _, err := c.UploadFile(context.Background(), t.TempDir()); err == nil {
		t.Error("directory accepted")
	}
}

func TestDownload(t *testing.T) {
	id := openapi_types.UUID{0xb7, 0xa1}
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("original bytes"))
	})
	c := mustClient(t, srv.URL, testKey)
	body, err := c.Download(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	body.Close()
	if string(b) != "original bytes" {
		t.Errorf("body = %q", b)
	}
	if rec.path != "/api/assets/"+id.String()+"/original" {
		t.Errorf("path = %s", rec.path)
	}
	if rec.header.Get("x-api-key") != testKey {
		t.Error("x-api-key missing on download")
	}
}

func TestThumbnail(t *testing.T) {
	id := openapi_types.UUID{0xb7, 0xa1}
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("webp"))
	})
	c := mustClient(t, srv.URL, testKey)
	body, err := c.Thumbnail(context.Background(), id, AssetMediaSizePreview)
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	if rec.path != "/api/assets/"+id.String()+"/thumbnail" || rec.query != "size=preview" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}
	body, err = c.Thumbnail(context.Background(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	if rec.query != "" {
		t.Errorf("query = %q, want none", rec.query)
	}
}

func TestDownloadError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(401, fixture(t, "error_unauthorized.json")))
	c := mustClient(t, srv.URL, "wrong")
	_, err := c.Download(context.Background(), openapi_types.UUID{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 || apiErr.Message != "Invalid API key" {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.Thumbnail(context.Background(), openapi_types.UUID{}, AssetMediaSizeThumbnail); !errors.As(err, &apiErr) {
		t.Fatalf("thumbnail err = %v", err)
	}
}

func TestDownloadTransportError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(200, nil))
	c := mustClient(t, srv.URL, testKey)
	srv.Close()
	if _, err := c.Download(context.Background(), openapi_types.UUID{}); err == nil {
		t.Error("want error from closed server")
	}
	if _, err := c.Upload(context.Background(), UploadRequest{Data: strings.NewReader("x"), Filename: "a.jpg"}); err == nil {
		t.Error("want error from closed server")
	}
}
