// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

func asUpload(calls []DownloadProgress) []UploadProgress {
	out := make([]UploadProgress, len(calls))
	for i, p := range calls {
		out[i] = UploadProgress{Sent: p.Received, Total: p.Total}
	}
	return out
}

func sizedHandler(data []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
	}
}

func TestDownloadWithProgress(t *testing.T) {
	data := bytes.Repeat([]byte{5}, 3<<20+123)
	srv, rec := newServer(t, sizedHandler(data))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xd1}
	var calls []DownloadProgress
	body, err := c.DownloadWithProgress(context.Background(), id, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if rec.path != "/api/assets/"+id.String()+"/original" {
		t.Errorf("path = %s", rec.path)
	}
	checkProgress(t, asUpload(calls), int64(len(data)))
}

func TestDownloadWithProgressUnknownLength(t *testing.T) {
	chunk := bytes.Repeat([]byte{9}, 100<<10)
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Flushing before the end makes the server send it chunked, with no
		// Content-Length.
		for range 10 {
			_, _ = w.Write(chunk)
			w.(http.Flusher).Flush()
		}
	})
	c := mustClient(t, srv.URL, testKey)
	var calls []DownloadProgress
	body, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, body)
	body.Close()
	if err != nil || n != 10*int64(len(chunk)) {
		t.Fatalf("read %d bytes, err %v", n, err)
	}
	if len(calls) == 0 {
		t.Fatal("no progress calls")
	}
	var prev int64
	for i, p := range calls {
		if p.Total != -1 {
			t.Errorf("call %d: Total = %d, want -1", i, p.Total)
		}
		if p.Received <= prev {
			t.Errorf("call %d: Received went from %d to %d", i, prev, p.Received)
		}
		if i < len(calls)-1 && p.Received-prev < minProgressStep {
			t.Errorf("call %d: only %d bytes after the previous call", i, p.Received-prev)
		}
		prev = p.Received
	}
	if prev != n {
		t.Errorf("last call: Received = %d, want %d", prev, n)
	}
}

func TestDownloadWithProgressDecompressed(t *testing.T) {
	// The transport asks for gzip on its own and unpacks it, so the
	// Content-Length on the wire doesn't match the bytes read.
	data := bytes.Repeat([]byte("abcdefgh"), 200<<10)
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write(data)
	_ = zw.Close()
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(zipped.Len()))
		_, _ = w.Write(zipped.Bytes())
	})
	c := mustClient(t, srv.URL, testKey)
	var calls []DownloadProgress
	body, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if len(calls) == 0 {
		t.Fatal("no progress calls")
	}
	for _, p := range calls {
		if p.Total != -1 {
			t.Errorf("call %+v, want Total -1", p)
		}
	}
	last := calls[len(calls)-1]
	if last.Total != -1 || last.Received != int64(len(data)) {
		t.Errorf("last call = %+v, want Received %d and Total -1", last, len(data))
	}
}

func TestDownloadWithProgressCutShort(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write(bytes.Repeat([]byte{1}, 400<<10))
	})
	c := mustClient(t, srv.URL, testKey)
	var calls []DownloadProgress
	body, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, body)
	body.Close()
	if err == nil {
		t.Fatal("expected an error for a short body")
	}
	if len(calls) == 0 {
		t.Fatal("no progress calls before the cut")
	}
	for _, p := range calls {
		if p.Total != 1000000 || p.Received >= p.Total {
			t.Errorf("call %+v for a body cut off before 1000000 bytes", p)
		}
	}
}

func TestDownloadWithProgressNilAndErrors(t *testing.T) {
	srv, _ := newServer(t, sizedHandler([]byte("plain")))
	c := mustClient(t, srv.URL, testKey)
	body, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(body); string(b) != "plain" {
		t.Errorf("body = %q", b)
	}
	body.Close()

	srv, _ = newServer(t, jsonHandler(http.StatusNotFound, []byte(`{"message":"Not found"}`)))
	c = mustClient(t, srv.URL, testKey)
	called := false
	if _, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, func(DownloadProgress) { called = true }); err == nil {
		t.Fatal("expected an API error")
	}
	if called {
		t.Error("progress called for an error response")
	}
}

func TestEmptyDownloadReportsOnce(t *testing.T) {
	srv, _ := newServer(t, sizedHandler(nil))
	c := mustClient(t, srv.URL, testKey)
	var calls []DownloadProgress
	body, err := c.DownloadWithProgress(context.Background(), openapi_types.UUID{}, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(body)
	body.Close()
	if len(calls) != 1 || calls[0] != (DownloadProgress{Received: 0, Total: 0}) {
		t.Errorf("calls = %+v, want one {0 0}", calls)
	}
}

func TestThumbnailWithProgress(t *testing.T) {
	data := bytes.Repeat([]byte{3}, 700<<10)
	srv, rec := newServer(t, sizedHandler(data))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{0xd2}
	var calls []DownloadProgress
	body, err := c.ThumbnailWithProgress(context.Background(), id, AssetMediaSizePreview, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, body)
	body.Close()
	if rec.path != "/api/assets/"+id.String()+"/thumbnail" || rec.query != "size=preview" {
		t.Errorf("request = %s?%s", rec.path, rec.query)
	}
	checkProgress(t, asUpload(calls), int64(len(data)))
}

func TestDownloadToFileWithProgress(t *testing.T) {
	data := bytes.Repeat([]byte{4}, 2<<20+7)
	srv, _ := newServer(t, sizedHandler(data))
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "clip.mp4")
	var calls []DownloadProgress
	n, err := c.DownloadToFileWithProgress(context.Background(), openapi_types.UUID{}, path, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); n != int64(len(data)) || !bytes.Equal(got, data) {
		t.Fatalf("n = %d, file has %d bytes, want %d", n, len(got), len(data))
	}
	checkProgress(t, asUpload(calls), int64(len(data)))
}
