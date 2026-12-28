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
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

func resumeData() []byte {
	data := make([]byte, 2<<20+777)
	for i := range data {
		data[i] = byte(i * 7)
	}
	return data
}

// rangeServer serves data with http.ServeContent, which handles Range and
// If-Range, after cutting off the first cuts answers halfway.
type rangeServer struct {
	mu      sync.Mutex
	data    []byte
	etag    string
	cuts    int
	headers []http.Header
	paths   []string
	queries []string
}

func (s *rangeServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.headers = append(s.headers, r.Header.Clone())
	s.paths = append(s.paths, r.URL.Path)
	s.queries = append(s.queries, r.URL.RawQuery)
	data, etag, cut := s.data, s.etag, s.cuts > 0
	if cut {
		s.cuts--
	}
	s.mu.Unlock()
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", "video/mp4")
	if cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data[:len(data)/2])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

func (s *rangeServer) header(i int) http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headers[i]
}

func (s *rangeServer) path(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paths[i]
}

func (s *rangeServer) query(i int) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	q, _ := url.ParseQuery(s.queries[i])
	return q
}

func (s *rangeServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.headers)
}

func TestResumableDownloadFresh(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `W/"abc"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	var calls []DownloadProgress
	n, err := c.ResumableDownload(context.Background(), openapi_types.UUID{1}, path, &ResumableDownloadOptions{
		OnProgress: func(p DownloadProgress) { calls = append(calls, p) },
	})
	if err != nil || n != int64(len(data)) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	checkFile(t, path, data)
	checkProgress(t, asUpload(calls), int64(len(data)))
	h := rs.header(0)
	if h.Get("Range") != "" || h.Get("Accept-Encoding") != "identity" {
		t.Errorf("first request headers: Range=%q Accept-Encoding=%q", h.Get("Range"), h.Get("Accept-Encoding"))
	}
	if rs.path(0) != "/api/assets/"+(openapi_types.UUID{1}).String()+"/original" {
		t.Errorf("path = %s", rs.path(0))
	}
}

func TestResumableDownloadResumes(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `"v1"`, cuts: 1}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	id := openapi_types.UUID{2}

	if _, err := c.ResumableDownload(context.Background(), id, path, nil); err == nil {
		t.Fatal("cut-off download succeeded")
	}
	st, err := os.Stat(path + ".part")
	if err != nil || st.Size() == 0 {
		t.Fatalf("partial file: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination exists after a failed download: %v", err)
	}
	have := st.Size()

	var calls []DownloadProgress
	n, err := c.ResumableDownload(context.Background(), id, path, &ResumableDownloadOptions{
		OnProgress: func(p DownloadProgress) { calls = append(calls, p) },
	})
	if err != nil || n != int64(len(data)) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	checkFile(t, path, data)
	h := rs.header(1)
	if got, want := h.Get("Range"), "bytes="+strconv.FormatInt(have, 10)+"-"; got != want {
		t.Errorf("Range = %q, want %q", got, want)
	}
	if h.Get("If-Range") != `"v1"` {
		t.Errorf("If-Range = %q", h.Get("If-Range"))
	}
	if len(calls) == 0 || calls[0].Received <= have || calls[len(calls)-1].Received != int64(len(data)) {
		t.Errorf("progress %+v, had %d", calls, have)
	}
	for _, p := range calls {
		if p.Total != int64(len(data)) {
			t.Errorf("Total = %d", p.Total)
		}
	}
}

func TestResumableDownloadChangedOnServer(t *testing.T) {
	old := resumeData()
	rs := &rangeServer{data: old, etag: `"v1"`, cuts: 1}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	if _, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil); err == nil {
		t.Fatal("cut-off download succeeded")
	}
	changed := bytes.Repeat([]byte{9}, 1<<20)
	rs.mu.Lock()
	rs.data, rs.etag = changed, `"v2"`
	rs.mu.Unlock()
	n, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil)
	if err != nil || n != int64(len(changed)) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	checkFile(t, path, changed)
	if rs.header(1).Get("If-Range") != `"v1"` {
		t.Errorf("If-Range = %q", rs.header(1).Get("If-Range"))
	}
}

func TestResumableDownloadNoValidatorNotKept(t *testing.T) {
	rs := &rangeServer{data: resumeData(), cuts: 1}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	if _, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil); err == nil {
		t.Fatal("cut-off download succeeded")
	}
	for _, p := range []string{path + ".part", path + ".part.meta"} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", p, err)
		}
	}
}

func TestResumableDownloadBadRangeStartsOver(t *testing.T) {
	data := resumeData()
	var calls atomic.Int32
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("Range") != "" {
			// Starts somewhere other than where the partial file ends.
			w.Header().Set("Content-Range", "bytes 0-9/"+strconv.Itoa(len(data)))
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[:10])
			return
		}
		_, _ = w.Write(data)
	})
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	writePartial(t, path, resumeKey(openapi_types.UUID{}, &ResumableDownloadOptions{}), data[:1000], `"v1"`, int64(len(data)))
	n, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil)
	if err != nil || n != int64(len(data)) || calls.Load() != 2 {
		t.Fatalf("n=%d err=%v calls=%d", n, err, calls.Load())
	}
	checkFile(t, path, data)
}

func TestResumableDownloadAlreadyComplete(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `"v1"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	writePartial(t, path, resumeKey(openapi_types.UUID{}, &ResumableDownloadOptions{}), data, `"v1"`, int64(len(data)))
	var calls []DownloadProgress
	n, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, &ResumableDownloadOptions{
		OnProgress: func(p DownloadProgress) { calls = append(calls, p) },
	})
	if err != nil || n != int64(len(data)) || rs.count() != 1 {
		t.Fatalf("n=%d err=%v requests=%d", n, err, rs.count())
	}
	checkFile(t, path, data)
	if len(calls) != 1 || calls[0] != (DownloadProgress{Received: n, Total: n}) {
		t.Errorf("progress %+v", calls)
	}
}

func TestResumableDownloadIgnoresBadMeta(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `"v1"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	if err := os.WriteFile(path+".part", data[:100], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".part.meta", []byte("something else\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil); err != nil {
		t.Fatal(err)
	}
	checkFile(t, path, data)
	if rs.header(0).Get("Range") != "" {
		t.Errorf("sent Range %q with unreadable state", rs.header(0).Get("Range"))
	}
}

func TestResumableDownloadVideoAndErrors(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `"v1"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{3}
	path := filepath.Join(t.TempDir(), "v.mp4")
	if _, err := c.ResumableDownload(context.Background(), id, path, &ResumableDownloadOptions{Video: true}); err != nil {
		t.Fatal(err)
	}
	checkFile(t, path, data)
	if rs.path(0) != "/api/assets/"+id.String()+"/video/playback" {
		t.Errorf("path = %s", rs.path(0))
	}

	srv404, _ := newServer(t, jsonHandler(404, []byte(`{"message":"Asset not found or asset is not a video","statusCode":404}`)))
	c404 := mustClient(t, srv404.URL, testKey)
	writePartial(t, path+"2", resumeKey(id, &ResumableDownloadOptions{Video: true}), data[:10], `"v1"`, int64(len(data)))
	var apiErr *APIError
	if _, err := c404.ResumableDownload(context.Background(), id, path+"2", &ResumableDownloadOptions{Video: true}); !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Fatalf("err = %v", err)
	}
	// A server error leaves the partial download for next time.
	if st, err := os.Stat(path + "2.part"); err != nil || st.Size() != 10 {
		t.Errorf("partial file after a server error: %v", err)
	}

	dir := t.TempDir()
	if _, err := c.ResumableDownload(context.Background(), id, dir, nil); err == nil {
		t.Error("downloading onto a directory succeeded")
	}
}

func TestResumableDownloadOtherAssetStartsOver(t *testing.T) {
	data := resumeData()
	rs := &rangeServer{data: data, etag: `"v1"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	// Same size and validator, but left by a playback download.
	writePartial(t, path, resumeKey(openapi_types.UUID{}, &ResumableDownloadOptions{Video: true}), data[:1000], `"v1"`, int64(len(data)))
	if _, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil); err != nil {
		t.Fatal(err)
	}
	checkFile(t, path, data)
	if got := rs.header(0).Get("Range"); got != "" {
		t.Errorf("sent Range %q for a partial of another download", got)
	}
}

func TestResumableDownloadEncodedRangeStartsOver(t *testing.T) {
	data := resumeData()
	var calls atomic.Int32
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Range", "bytes 1000-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("not the file"))
			return
		}
		_, _ = w.Write(data)
	})
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.mp4")
	writePartial(t, path, resumeKey(openapi_types.UUID{}, &ResumableDownloadOptions{}), data[:1000], `"v1"`, int64(len(data)))
	n, err := c.ResumableDownload(context.Background(), openapi_types.UUID{}, path, nil)
	if err != nil || n != int64(len(data)) || calls.Load() != 2 {
		t.Fatalf("n=%d err=%v calls=%d", n, err, calls.Load())
	}
	checkFile(t, path, data)
}

func TestVideoPlaybackWithProgress(t *testing.T) {
	data := resumeData()
	srv, rec := newServer(t, sizedHandler(data))
	c := mustClient(t, srv.URL, testKey)
	id := openapi_types.UUID{4}
	var calls []DownloadProgress
	body, err := c.VideoPlaybackWithProgress(context.Background(), id, func(p DownloadProgress) { calls = append(calls, p) })
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(body)
	body.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
	if rec.path != "/api/assets/"+id.String()+"/video/playback" {
		t.Errorf("path = %s", rec.path)
	}
	checkProgress(t, asUpload(calls), int64(len(data)))

	body, err = c.VideoPlayback(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(body)
	body.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("VideoPlayback read %d bytes", len(got))
	}
}

func TestParseContentRange(t *testing.T) {
	for _, tc := range []struct {
		in               string
		start, end, size int64
		ok               bool
	}{
		{"bytes 0-9/10", 0, 9, 10, true},
		{"bytes 100-199/1000", 100, 199, 1000, true},
		{"bytes 0-9/*", 0, 0, 0, false},
		{"bytes 5-4/10", 0, 0, 0, false},
		{"bytes 0-10/10", 0, 0, 0, false},
		{"items 0-9/10", 0, 0, 0, false},
		{"", 0, 0, 0, false},
	} {
		s, e, n, ok := parseContentRange(tc.in)
		if s != tc.start || e != tc.end || n != tc.size || ok != tc.ok {
			t.Errorf("%q: %d %d %d %v", tc.in, s, e, n, ok)
		}
	}
	if n, ok := parseUnsatisfiedRange("bytes */42"); n != 42 || !ok {
		t.Errorf("bytes */42: %d %v", n, ok)
	}
}

func writePartial(t *testing.T, path, key string, data []byte, validator string, total int64) {
	t.Helper()
	if err := os.WriteFile(path+".part", data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeResumeMeta(path+".part.meta", key, validator, total); err != nil {
		t.Fatal(err)
	}
}

func checkFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s: %d bytes, want %d (err %v)", path, len(got), len(want), err)
	}
	for _, p := range []string{path + ".part", path + ".part.meta"} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind: %v", p, err)
		}
	}
}

func TestResumableDownloadSharedLinkResumes(t *testing.T) {
	data := resumeData()
	for _, video := range []bool{false, true} {
		rs := &rangeServer{data: data, etag: `"s1"`, cuts: 1}
		srv, _ := newServer(t, rs.serve)
		c := mustClient(t, srv.URL, testKey)
		path := filepath.Join(t.TempDir(), "a.mp4")
		id := openapi_types.UUID{0x5a}
		opts := &ResumableDownloadOptions{Video: video, SharedLinkKey: "k1"}
		if _, err := c.ResumableDownload(context.Background(), id, path, opts); err == nil {
			t.Fatal("cut-off download succeeded")
		}
		meta, err := os.ReadFile(path + ".part.meta")
		if err != nil || bytes.Contains(meta, []byte("k1")) {
			t.Fatalf("meta %q, err %v", meta, err)
		}
		n, err := c.ResumableDownload(context.Background(), id, path, opts)
		if err != nil || n != int64(len(data)) {
			t.Fatalf("video=%v: n=%d err=%v", video, n, err)
		}
		checkFile(t, path, data)
		if rs.header(1).Get("Range") == "" || rs.header(1).Get("If-Range") != `"s1"` {
			t.Errorf("video=%v: second request not a range: %v", video, rs.header(1))
		}
		for i := 0; i < 2; i++ {
			if q := rs.query(i); q.Get("key") != "k1" || q.Has("slug") {
				t.Errorf("video=%v request %d query = %v", video, i, q)
			}
		}
	}
}

func TestResumableDownloadSharedLinkSlugAndKey(t *testing.T) {
	rs := &rangeServer{data: []byte("hello"), etag: `"e"`}
	srv, _ := newServer(t, rs.serve)
	c := mustClient(t, srv.URL, testKey)
	path := filepath.Join(t.TempDir(), "a.jpg")
	if _, err := c.ResumableDownload(context.Background(), openapi_types.UUID{0x5b}, path, &ResumableDownloadOptions{SharedLinkSlug: "trip", Edited: ptrTo(false)}); err != nil {
		t.Fatal(err)
	}
	if q := rs.query(0); q.Get("slug") != "trip" || q.Has("key") || q.Get("edited") != "false" {
		t.Errorf("query = %v", q)
	}
	// A partial file from a shared-link download is not resumed by a plain one.
	shared := resumeKey(openapi_types.UUID{0x5b}, &ResumableDownloadOptions{SharedLinkSlug: "trip"})
	plain := resumeKey(openapi_types.UUID{0x5b}, &ResumableDownloadOptions{})
	video := resumeKey(openapi_types.UUID{0x5b}, &ResumableDownloadOptions{Video: true, SharedLinkKey: "k"})
	if shared == plain || video != resumeKey(openapi_types.UUID{0x5b}, &ResumableDownloadOptions{Video: true}) {
		t.Errorf("keys: shared %q plain %q video %q", shared, plain, video)
	}
}
