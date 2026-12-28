// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLibrary is a fake Immich server for UploadMissing: it knows some
// checksums and stores uploads.
type fakeLibrary struct {
	t  *testing.T
	mu sync.Mutex
	// known maps a hex checksum to an asset id.
	known   map[string]string
	trashed map[string]bool
	// override, if set, answers a check item instead of the default logic.
	override func(item AssetBulkUploadCheckItem) (AssetBulkUploadCheckResult, bool)
	// onCheck runs before a check is answered.
	onCheck func()
	// onUpload runs before an upload is answered.
	onUpload func()
	// duplicateOnUpload answers every upload as a duplicate.
	duplicateOnUpload bool
	// uploadStatus, if set, answers uploads with this status after reading them.
	uploadStatus int
	// failUploads answers this many uploads with 500 before going on as usual.
	failUploads int
	// allowBroken accepts upload bodies cut off by a cancelled client.
	allowBroken bool

	checks    [][]AssetBulkUploadCheckItem
	uploads   []uploadSeen
	nextID    int
	inFlight  int
	maxFlight int
}

func newFakeLibrary(t *testing.T) (*fakeLibrary, *Client) {
	t.Helper()
	lib := &fakeLibrary{t: t, known: map[string]string{}, trashed: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(lib.serve))
	t.Cleanup(srv.Close)
	return lib, mustClient(t, srv.URL, testKey)
}

func (l *fakeLibrary) id() string {
	l.nextID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", l.nextID)
}

func (l *fakeLibrary) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/assets/bulk-upload-check":
		if l.onCheck != nil {
			l.onCheck()
		}
		var dto AssetBulkUploadCheckDto
		if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
			l.t.Errorf("check body: %v", err)
		}
		l.mu.Lock()
		l.checks = append(l.checks, dto.Assets)
		out := AssetBulkUploadCheckResponseDto{Results: []AssetBulkUploadCheckResult{}}
		for _, item := range dto.Assets {
			if l.override != nil {
				if res, ok := l.override(item); ok {
					if res.Id != "" {
						out.Results = append(out.Results, res)
					}
					continue
				}
			}
			res := AssetBulkUploadCheckResult{Id: item.Id, Action: AssetUploadActionAccept}
			if id, ok := l.known[item.Checksum]; ok {
				reason := AssetRejectReasonDuplicate
				uid := UUID{}
				_ = uid.UnmarshalText([]byte(id))
				trashed := l.trashed[item.Checksum]
				res = AssetBulkUploadCheckResult{Id: item.Id, Action: AssetUploadActionReject, Reason: &reason, AssetId: &uid, IsTrashed: &trashed}
			}
			out.Results = append(out.Results, res)
		}
		l.mu.Unlock()
		b, _ := json.Marshal(out)
		jsonHandler(200, b)(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/assets":
		l.mu.Lock()
		l.inFlight++
		l.maxFlight = max(l.maxFlight, l.inFlight)
		l.mu.Unlock()
		if l.onUpload != nil {
			l.onUpload()
		}
		seen, err := parseUploadSoft(r)
		l.mu.Lock()
		l.inFlight--
		if err != nil {
			// The client gave up mid-body (cancellation); nothing to store.
			l.mu.Unlock()
			if r.Context().Err() == nil && !l.allowBroken {
				l.t.Errorf("upload body: %v", err)
			}
			return
		}
		l.uploads = append(l.uploads, seen)
		if l.uploadStatus != 0 {
			l.mu.Unlock()
			jsonHandler(l.uploadStatus, []byte(`{"message":"nope"}`))(w, r)
			return
		}
		if l.failUploads > 0 {
			l.failUploads--
			l.mu.Unlock()
			jsonHandler(500, []byte(`{"message":"nope"}`))(w, r)
			return
		}
		status, code := "created", 201
		id, ok := l.known[seen.checksum]
		if l.duplicateOnUpload && ok {
			status, code = "duplicate", 200
		} else {
			id = l.id()
			l.known[seen.checksum] = id
		}
		l.mu.Unlock()
		jsonHandler(code, []byte(fmt.Sprintf(`{"id":%q,"status":%q}`, id, status)))(w, r)
	default:
		l.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	}
}

func parseUploadSoft(r *http.Request) (uploadSeen, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return uploadSeen{}, err
	}
	seen := uploadSeen{fields: map[string]string{}, checksum: r.Header.Get("x-immich-checksum")}
	mr := multipart.NewReader(r.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return seen, nil
		}
		if err != nil {
			return seen, err
		}
		b, err := io.ReadAll(p)
		if err != nil {
			return seen, err
		}
		if p.FormName() == "assetData" {
			seen.filename, seen.data = p.FileName(), b
		} else {
			seen.fields[p.FormName()] = string(b)
		}
	}
}

func sha1Hex(b []byte) string {
	s := sha1.Sum(b)
	return hex.EncodeToString(s[:])
}

func writeFiles(t *testing.T, files map[string]string) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[name] = p
	}
	return dir, paths
}

func TestUploadMissing(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, p := writeFiles(t, map[string]string{
		"a.jpg": "already there",
		"b.jpg": "new file b",
		"c.jpg": "new file c",
		"d.jpg": "new file b", // same bytes as b
		"e.jpg": "in the trash",
	})
	lib.known[sha1Hex([]byte("already there"))] = "00000000-0000-4000-8000-0000000000aa"
	lib.known[sha1Hex([]byte("in the trash"))] = "00000000-0000-4000-8000-0000000000bb"
	lib.trashed[sha1Hex([]byte("in the trash"))] = true

	paths := []string{p["a.jpg"], p["b.jpg"], filepath.Join(dir, "missing.jpg"), p["c.jpg"], p["d.jpg"], dir, p["e.jpg"]}
	var calls []string
	res, err := c.UploadMissing(context.Background(), paths, &UploadMissingOptions{
		OnResult: func(r UploadMissingResult) { calls = append(calls, r.Path) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != len(paths) {
		t.Fatalf("%d results", len(res))
	}
	for i, r := range res {
		if r.Path != paths[i] {
			t.Errorf("result %d is for %s", i, r.Path)
		}
	}
	want := []UploadMissingStatus{UploadMissingSkipped, UploadMissingUploaded, UploadMissingFailed, UploadMissingUploaded, UploadMissingSkipped, UploadMissingFailed, UploadMissingSkipped}
	for i, w := range want {
		if res[i].Status != w {
			t.Errorf("%s: status %s, want %s (err %v)", filepath.Base(paths[i]), res[i].Status, w, res[i].Err)
		}
	}
	if res[0].AssetID.String() != "00000000-0000-4000-8000-0000000000aa" || res[0].IsTrashed {
		t.Errorf("a: %+v", res[0])
	}
	if res[4].AssetID != res[1].AssetID {
		t.Errorf("d should point at b's asset: %v vs %v", res[4].AssetID, res[1].AssetID)
	}
	if !res[6].IsTrashed {
		t.Errorf("e: not marked trashed")
	}
	if !errors.Is(res[2].Err, os.ErrNotExist) {
		t.Errorf("missing file: %v", res[2].Err)
	}
	if res[2].Checksum != "" || res[1].Checksum != sha1Hex([]byte("new file b")) {
		t.Errorf("checksums: %q %q", res[2].Checksum, res[1].Checksum)
	}
	if len(lib.uploads) != 2 {
		t.Fatalf("%d uploads, want 2 (b and c)", len(lib.uploads))
	}
	for _, u := range lib.uploads {
		if u.checksum != sha1Hex(u.data) {
			t.Errorf("upload %s sent checksum %s for its data", u.filename, u.checksum)
		}
	}
	if len(lib.checks) != 1 || len(lib.checks[0]) != 4 {
		t.Fatalf("checks = %v, want one with 4 unique checksums", lib.checks)
	}
	for _, item := range lib.checks[0] {
		if item.Id != item.Checksum {
			t.Errorf("item id %q, checksum %q", item.Id, item.Checksum)
		}
	}
	if len(calls) != len(paths) {
		t.Errorf("OnResult called %d times", len(calls))
	}
}

func TestUploadMissingBatches(t *testing.T) {
	lib, c := newFakeLibrary(t)
	files := map[string]string{}
	var paths []string
	for i := range 5 {
		name := fmt.Sprintf("%d.jpg", i)
		files[name] = "content " + name
	}
	_, p := writeFiles(t, files)
	for i := range 5 {
		paths = append(paths, p[fmt.Sprintf("%d.jpg", i)])
	}
	res, err := c.UploadMissing(context.Background(), paths, &UploadMissingOptions{BatchSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(lib.checks) != 3 {
		t.Errorf("%d checks, want 3", len(lib.checks))
	}
	for _, r := range res {
		if r.Status != UploadMissingUploaded {
			t.Errorf("%s: %s %v", r.Path, r.Status, r.Err)
		}
	}

	// A second run sends nothing.
	before := len(lib.uploads)
	res, err = c.UploadMissing(context.Background(), paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Status != UploadMissingSkipped {
			t.Errorf("rerun %s: %s", r.Path, r.Status)
		}
	}
	if len(lib.uploads) != before {
		t.Errorf("rerun uploaded %d files", len(lib.uploads)-before)
	}
}

func TestUploadMissingConcurrency(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.onUpload = func() { time.Sleep(30 * time.Millisecond) }
	files := map[string]string{}
	for i := range 8 {
		files[fmt.Sprintf("%d.jpg", i)] = fmt.Sprint("file ", i)
	}
	_, p := writeFiles(t, files)
	var paths []string
	for _, v := range p {
		paths = append(paths, v)
	}
	if _, err := c.UploadMissing(context.Background(), paths, &UploadMissingOptions{Concurrency: 3}); err != nil {
		t.Fatal(err)
	}
	lib.mu.Lock()
	defer lib.mu.Unlock()
	if lib.maxFlight > 3 {
		t.Errorf("%d uploads at once, limit 3", lib.maxFlight)
	}
	if lib.maxFlight < 2 {
		t.Errorf("uploads never overlapped (max %d)", lib.maxFlight)
	}
	if len(lib.uploads) != 8 {
		t.Errorf("%d uploads", len(lib.uploads))
	}
}

func TestUploadMissingCheckFails(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(500, fixture(t, "error_unauthorized.json")))
	c := mustClient(t, srv.URL, testKey)
	_, p := writeFiles(t, map[string]string{"a.jpg": "a", "b.jpg": "b"})
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		var apiErr *APIError
		if r.Status != UploadMissingFailed || !errors.As(r.Err, &apiErr) || apiErr.StatusCode != 500 {
			t.Errorf("%s: %s %v", r.Path, r.Status, r.Err)
		}
		if r.Checksum == "" {
			t.Errorf("%s: checksum missing", r.Path)
		}
	}
}

func TestUploadMissingRejected(t *testing.T) {
	lib, c := newFakeLibrary(t)
	_, p := writeFiles(t, map[string]string{"a.txt": "not a photo", "b.jpg": "left out", "c.jpg": "fine"})
	lib.override = func(item AssetBulkUploadCheckItem) (AssetBulkUploadCheckResult, bool) {
		switch item.Checksum {
		case sha1Hex([]byte("not a photo")):
			reason := AssetRejectReasonUnsupportedFormat
			return AssetBulkUploadCheckResult{Id: item.Id, Action: AssetUploadActionReject, Reason: &reason}, true
		case sha1Hex([]byte("left out")):
			return AssetBulkUploadCheckResult{}, true // no result at all
		}
		return AssetBulkUploadCheckResult{}, false
	}
	res, err := c.UploadMissing(context.Background(), []string{p["a.txt"], p["b.jpg"], p["c.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rej *UploadRejectedError
	if !errors.As(res[0].Err, &rej) || rej.Reason != "unsupported-format" {
		t.Errorf("a: %v", res[0].Err)
	}
	if !errors.As(res[1].Err, &rej) || rej.Reason != "no result" {
		t.Errorf("b: %v", res[1].Err)
	}
	if res[2].Status != UploadMissingUploaded || len(lib.uploads) != 1 {
		t.Errorf("c: %s, %d uploads", res[2].Status, len(lib.uploads))
	}
}

func TestUploadMissingFileChangedAfterHash(t *testing.T) {
	lib, c := newFakeLibrary(t)
	_, p := writeFiles(t, map[string]string{"a.jpg": "original!", "b.jpg": "untouched"})
	lib.onCheck = func() {
		// Same size, new content and time, after the hash but before the upload.
		if err := os.WriteFile(p["a.jpg"], []byte("rewritten"), 0o600); err != nil {
			t.Error(err)
		}
		later := time.Now().Add(time.Hour)
		_ = os.Chtimes(p["a.jpg"], later, later)
	}
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var changed *FileChangedError
	if !errors.As(res[0].Err, &changed) || changed.Path != p["a.jpg"] {
		t.Errorf("a: %s %v", res[0].Status, res[0].Err)
	}
	if res[1].Status != UploadMissingUploaded {
		t.Errorf("b: %s %v", res[1].Status, res[1].Err)
	}
	for _, u := range lib.uploads {
		if u.filename == "a.jpg" {
			t.Error("changed file was uploaded")
		}
	}
}

func TestUploadMissingReplacedAfterHash(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, p := writeFiles(t, map[string]string{"a.jpg": "first"})
	lib.onCheck = func() {
		tmp := filepath.Join(dir, "tmp")
		if err := os.WriteFile(tmp, []byte("other"), 0o600); err != nil {
			t.Error(err)
		}
		st, _ := os.Stat(p["a.jpg"])
		_ = os.Chtimes(tmp, st.ModTime(), st.ModTime())
		if err := os.Rename(tmp, p["a.jpg"]); err != nil {
			t.Error(err)
		}
	}
	res, _ := c.UploadMissing(context.Background(), []string{p["a.jpg"]}, nil)
	var changed *FileChangedError
	if !errors.As(res[0].Err, &changed) {
		t.Errorf("replaced file: %s %v", res[0].Status, res[0].Err)
	}
	if len(lib.uploads) != 0 {
		t.Error("replaced file was uploaded")
	}
}

func TestUploadMissingDuplicateOnUpload(t *testing.T) {
	lib, c := newFakeLibrary(t)
	_, p := writeFiles(t, map[string]string{"a.jpg": "raced"})
	sum := sha1Hex([]byte("raced"))
	// The check says new, then someone else uploads it first.
	lib.override = func(item AssetBulkUploadCheckItem) (AssetBulkUploadCheckResult, bool) {
		return AssetBulkUploadCheckResult{Id: item.Id, Action: AssetUploadActionAccept}, true
	}
	lib.known[sum] = "00000000-0000-4000-8000-0000000000cc"
	lib.duplicateOnUpload = true
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != UploadMissingSkipped || res[0].AssetID.String() != "00000000-0000-4000-8000-0000000000cc" {
		t.Errorf("%+v", res[0])
	}
}

func TestUploadMissingGroupRetriesNextCopy(t *testing.T) {
	lib, c := newFakeLibrary(t)
	_, p := writeFiles(t, map[string]string{"a.jpg": "same", "b.jpg": "same"})
	lib.onCheck = func() {
		// Make the first copy unreadable as the same file, so the second one goes up.
		_ = os.Remove(p["a.jpg"])
	}
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != UploadMissingFailed || res[1].Status != UploadMissingUploaded {
		t.Errorf("a: %s %v, b: %s %v", res[0].Status, res[0].Err, res[1].Status, res[1].Err)
	}
	if len(lib.uploads) != 1 || lib.uploads[0].filename != "b.jpg" {
		t.Errorf("uploads: %d", len(lib.uploads))
	}
}

func TestUploadMissingServerErrorFailsGroup(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.uploadStatus = 500
	_, p := writeFiles(t, map[string]string{"a.jpg": "same", "b.jpg": "same"})
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var apiErr *APIError
	for _, r := range res {
		if r.Status != UploadMissingFailed || !errors.As(r.Err, &apiErr) {
			t.Errorf("%s: %s %v", r.Path, r.Status, r.Err)
		}
	}
	if len(lib.uploads) != 1 {
		t.Errorf("%d uploads, want 1: the same bytes were sent again after a server error", len(lib.uploads))
	}
}

func TestUploadMissingFileGrowsDuringUpload(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.allowBroken = true
	_, p := writeFiles(t, map[string]string{"a.jpg": "short"})
	// Runs after the pre-upload check and before the body is read.
	grow := func(_ context.Context, req *http.Request) error {
		if req.URL.Path != "/api/assets" {
			return nil
		}
		f, err := os.OpenFile(p["a.jpg"], os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString(" and longer")
		return err
	}
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"]}, nil, grow)
	if err != nil {
		t.Fatal(err)
	}
	var changed *FileChangedError
	if res[0].Status != UploadMissingFailed || !errors.As(res[0].Err, &changed) {
		t.Errorf("%s %v", res[0].Status, res[0].Err)
	}
	lib.mu.Lock()
	defer lib.mu.Unlock()
	if len(lib.uploads) != 0 {
		t.Error("the grown file was stored")
	}
}

func TestUploadMissingCancel(t *testing.T) {
	lib, c := newFakeLibrary(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	files := map[string]string{}
	for i := range 6 {
		files[fmt.Sprintf("%d.jpg", i)] = fmt.Sprint("cancel ", i)
	}
	_, p := writeFiles(t, files)
	var paths []string
	for i := range 6 {
		paths = append(paths, p[fmt.Sprintf("%d.jpg", i)])
	}
	var once sync.Once
	lib.allowBroken = true
	lib.onUpload = func() { once.Do(cancel) }
	res, err := c.UploadMissing(ctx, paths, &UploadMissingOptions{BatchSize: 3, Concurrency: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(lib.checks) != 1 {
		t.Errorf("%d checks after cancel, want 1", len(lib.checks))
	}
	failed := 0
	for _, r := range res {
		if r.Path == "" {
			t.Error("result without path")
		}
		if r.Status == UploadMissingFailed {
			if !errors.Is(r.Err, context.Canceled) {
				t.Errorf("%s: %v", r.Path, r.Err)
			}
			failed++
		}
	}
	if failed < 5 {
		t.Errorf("%d failed after cancel, want at least 5", failed)
	}
}

func TestUploadMissingCancelWhileHashing(t *testing.T) {
	_, c := newFakeLibrary(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, p := writeFiles(t, map[string]string{"a.jpg": "a"})
	res, err := c.UploadMissing(ctx, []string{p["a.jpg"]}, nil)
	if !errors.Is(err, context.Canceled) || res[0].Status != UploadMissingFailed {
		t.Errorf("err %v, %+v", err, res[0])
	}
}

func TestUploadMissingEmpty(t *testing.T) {
	_, c := newFakeLibrary(t)
	res, err := c.UploadMissing(context.Background(), nil, nil)
	if err != nil || len(res) != 0 {
		t.Errorf("%v %v", res, err)
	}
}

func TestExactReader(t *testing.T) {
	read := func(content string, size int64) ([]byte, error) {
		return io.ReadAll(&exactReader{r: strings.NewReader(content), left: size, path: "f"})
	}
	if b, err := read("hello", 5); err != nil || string(b) != "hello" {
		t.Errorf("exact: %q %v", b, err)
	}
	var changed *FileChangedError
	if _, err := read("hell", 5); !errors.As(err, &changed) {
		t.Errorf("short: %v", err)
	}
	if _, err := read("hello!", 5); !errors.As(err, &changed) {
		t.Errorf("long: %v", err)
	}
	if b, err := read("", 0); err != nil || len(b) != 0 {
		t.Errorf("empty: %q %v", b, err)
	}
}

func TestUploadHashedRefusesStaleFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, info, err := hashFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after!"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	_ = os.Chtimes(path, later, later)
	srv := newServerNoRead(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("stale file was sent")
	})
	c := mustClient(t, srv.URL, testKey)
	_, err = c.uploadHashed(context.Background(), hashedFile{path: path, checksum: sum, info: info}, nil, nil)
	var changed *FileChangedError
	if !errors.As(err, &changed) {
		t.Errorf("err = %v", err)
	}
}

// checkCount reads len(l.checks) under the lock.
func (l *fakeLibrary) checkCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.checks)
}

// waitFor fails the test instead of hanging if ch is never closed. The
// timeout is only a guard; the tests below don't depend on timing.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Errorf("timed out waiting for %s", what)
	}
}

func TestUploadMissingHashesNextBatchDuringUploads(t *testing.T) {
	lib, c := newFakeLibrary(t)
	_, p := writeFiles(t, map[string]string{"a.jpg": "batch one", "b.jpg": "batch two"})
	paths := []string{p["a.jpg"], p["b.jpg"]}
	hashedB := make(chan struct{})
	hash := func(ctx context.Context, path string) (string, os.FileInfo, error) {
		sum, info, err := hashFile(ctx, path)
		if path == p["b.jpg"] {
			close(hashedB)
		}
		return sum, info, err
	}
	// a's upload is held until b has been hashed, which only happens if
	// hashing runs ahead of the uploads.
	lib.onUpload = func() { waitFor(t, hashedB, "the next batch to be hashed") }
	var calls []string
	res, err := c.uploadMissing(context.Background(), paths, &UploadMissingOptions{
		BatchSize: 1,
		OnResult:  func(r UploadMissingResult) { calls = append(calls, r.Path) },
	}, hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Status != UploadMissingUploaded {
			t.Errorf("%s: %s %v", r.Path, r.Status, r.Err)
		}
	}
	if len(calls) != 2 || calls[0] != paths[0] || calls[1] != paths[1] {
		t.Errorf("OnResult order %v", calls)
	}
	if n := lib.checkCount(); n != 2 {
		t.Errorf("%d checks, want 2", n)
	}
}

func TestUploadMissingReadErrorWaitsForItsBatch(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, p := writeFiles(t, map[string]string{"a.jpg": "first a", "b.jpg": "first b"})
	missing := filepath.Join(dir, "missing.jpg")
	paths := []string{p["a.jpg"], p["b.jpg"], missing}
	triedMissing := make(chan struct{})
	hash := func(ctx context.Context, path string) (string, os.FileInfo, error) {
		sum, info, err := hashFile(ctx, path)
		if path == missing {
			close(triedMissing)
		}
		return sum, info, err
	}
	// The first batch's uploads wait until the second batch has already
	// failed to read its file, so a result reported too early would show up
	// before a and b.
	lib.onUpload = func() { waitFor(t, triedMissing, "the missing file to be hashed") }
	var calls []string
	res, err := c.uploadMissing(context.Background(), paths, &UploadMissingOptions{
		BatchSize: 2,
		OnResult:  func(r UploadMissingResult) { calls = append(calls, r.Path) },
	}, hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res[2].Status != UploadMissingFailed || !errors.Is(res[2].Err, os.ErrNotExist) {
		t.Errorf("missing: %+v", res[2])
	}
	if len(calls) != 3 || calls[2] != missing {
		t.Errorf("OnResult order %v, want the missing file last", calls)
	}
	if n := lib.checkCount(); n != 1 {
		t.Errorf("%d checks, want 1 (the second batch has nothing to check)", n)
	}
}

func TestUploadMissingCancelStopsHashingAhead(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.allowBroken = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, p := writeFiles(t, map[string]string{"a.jpg": "c a", "b.jpg": "c b", "c.jpg": "c c"})
	paths := []string{p["a.jpg"], p["b.jpg"], p["c.jpg"]}
	var mu sync.Mutex
	var hashed []string
	startedB := make(chan struct{})
	hashReturned := make(chan struct{})
	hash := func(ctx context.Context, path string) (string, os.FileInfo, error) {
		mu.Lock()
		hashed = append(hashed, path)
		mu.Unlock()
		if path == p["b.jpg"] {
			defer close(hashReturned)
			close(startedB)
			<-ctx.Done() // a slow file: only cancellation ends it
			return "", nil, ctx.Err()
		}
		return hashFile(ctx, path)
	}
	lib.onUpload = func() {
		waitFor(t, startedB, "b's hash to start")
		cancel()
	}
	res, err := c.uploadMissing(ctx, paths, &UploadMissingOptions{BatchSize: 1}, hash, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-hashReturned:
	default:
		t.Error("hashing goroutine still running after return")
	}
	for _, r := range res[1:] {
		if r.Status != UploadMissingFailed || !errors.Is(r.Err, context.Canceled) {
			t.Errorf("%s: %s %v", r.Path, r.Status, r.Err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hashed) != 2 {
		t.Errorf("hashed %v, want only a and b", hashed)
	}
	if n := lib.checkCount(); n != 1 {
		t.Errorf("%d checks after cancel, want 1", n)
	}
}
