// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// legacyPage is testdata/search.json with its one item renamed and the given
// nextCursor and nextPage (nil for null).
func legacyPage(t *testing.T, name string, nextCursor, nextPage any) []byte {
	t.Helper()
	var page map[string]map[string]any
	if err := json.Unmarshal(fixture(t, "search.json"), &page); err != nil {
		t.Fatal(err)
	}
	item := page["assets"]["items"].([]any)[0].(map[string]any)
	item["originalFileName"] = name
	page["assets"]["nextCursor"] = nextCursor
	page["assets"]["nextPage"] = nextPage
	b, _ := json.Marshal(page)
	return b
}

// pagingServer answers each request with pages[i] and records the request
// bodies.
func pagingServer(t *testing.T, path string, pages ...[]byte) (*Client, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("path = %s, want %s", r.URL.Path, path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		i := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		if i >= len(pages) {
			t.Errorf("unexpected request %d: %v", i+1, body)
			w.WriteHeader(500)
			return
		}
		jsonHandler(200, pages[i])(w, r)
	})
	return mustClient(t, srv.URL, testKey), func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), bodies...)
	}
}

func names(t *testing.T, pages [][]AssetResponseDto) string {
	t.Helper()
	var out []string
	for _, p := range pages {
		var ns []string
		for _, a := range p {
			ns = append(ns, a.OriginalFileName)
		}
		out = append(out, strings.Join(ns, ","))
	}
	return fmt.Sprint(out)
}

func TestSearchAssetPagesLegacyPageNumbers(t *testing.T) {
	c, bodies := pagingServer(t, "/api/search/metadata",
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "b.jpg", nil, "3"),
		legacyPage(t, "c.jpg", nil, nil),
	)
	fav := true
	filter := MetadataSearchDto{IsFavorite: &fav}
	var pages [][]AssetResponseDto
	for p, err := range c.SearchAssetPages(context.Background(), filter) {
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, p)
	}
	if got := names(t, pages); got != "[a.jpg b.jpg c.jpg]" {
		t.Errorf("pages = %s", got)
	}
	var sent []string
	for _, b := range bodies() {
		if b["isFavorite"] != true {
			t.Errorf("filter not sent: %v", b)
		}
		if _, ok := b["cursor"]; ok {
			t.Errorf("cursor sent on a flat request: %v", b)
		}
		sent = append(sent, fmt.Sprint(b["page"]))
	}
	if fmt.Sprint(sent) != "[<nil> 2 3]" {
		t.Errorf("pages sent = %v", sent)
	}
	if filter.Page != nil || filter.Cursor != nil {
		t.Error("caller's filter was modified")
	}
}

func TestSearchAllFollowsPageNumbers(t *testing.T) {
	// Before 0.1.1 SearchAll only followed nextCursor and stopped after the
	// first page of a flat request.
	c, _ := pagingServer(t, "/api/search/metadata",
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "b.jpg", nil, nil),
	)
	var got []string
	for a, err := range c.SearchAll(context.Background(), MetadataSearchDto{}) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, a.OriginalFileName)
	}
	if fmt.Sprint(got) != "[a.jpg b.jpg]" {
		t.Errorf("assets = %v", got)
	}
}

func TestSearchAssetPagesCursor(t *testing.T) {
	c, bodies := pagingServer(t, "/api/search/metadata",
		legacyPage(t, "a.jpg", "c1", nil),
		legacyPage(t, "b.jpg", "c2", nil),
		legacyPage(t, "c.jpg", nil, nil),
	)
	order := SearchOrder{}
	all, err := CollectAssets(c.SearchAssetPages(context.Background(), MetadataSearchDto{OrderBy: &order}))
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[2].OriginalFileName != "c.jpg" {
		t.Errorf("all = %d assets", len(all))
	}
	var sent []string
	for _, b := range bodies() {
		if _, ok := b["page"]; ok {
			t.Errorf("page sent on a cursor request: %v", b)
		}
		sent = append(sent, fmt.Sprint(b["cursor"]))
	}
	if fmt.Sprint(sent) != "[<nil> c1 c2]" {
		t.Errorf("cursors sent = %v", sent)
	}
}

func TestSearchSmartPages(t *testing.T) {
	q := "beach"
	c, bodies := pagingServer(t, "/api/search/smart",
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "b.jpg", nil, nil),
	)
	var got []string
	for a, err := range c.SearchSmartAll(context.Background(), SmartSearchDto{Query: &q}) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, a.OriginalFileName)
	}
	if fmt.Sprint(got) != "[a.jpg b.jpg]" {
		t.Errorf("assets = %v", got)
	}
	if b := bodies(); len(b) != 2 || b[1]["query"] != "beach" || b[1]["page"] != float64(2) {
		t.Errorf("bodies = %v", b)
	}
}

func TestSearchSmartPagesUnsupportedPaging(t *testing.T) {
	// An older server answers a request with filter set with a page number,
	// which it won't take back together with filter.
	c, bodies := pagingServer(t, "/api/search/smart",
		legacyPage(t, "a.jpg", nil, "2"),
	)
	q := "beach"
	var pages [][]AssetResponseDto
	var gotErr error
	for p, err := range c.SearchSmartPages(context.Background(), SmartSearchDto{Query: &q, Filter: &SearchFilter{}}) {
		if err != nil {
			gotErr = err
			continue
		}
		pages = append(pages, p)
	}
	if !errors.Is(gotErr, ErrUnsupportedPaging) {
		t.Fatalf("err = %v", gotErr)
	}
	var pe *PagingError
	if !errors.As(gotErr, &pe) || pe.Operation != "SearchSmart" {
		t.Errorf("err = %#v", gotErr)
	}
	if names(t, pages) != "[a.jpg]" {
		t.Errorf("first page not yielded before the error: %s", names(t, pages))
	}
	if len(bodies()) != 1 {
		t.Errorf("sent %d requests, want 1", len(bodies()))
	}
}

func TestSearchAssetPagesRepeatedPage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pages  [][]byte
		filter MetadataSearchDto
	}{
		{"cursor", [][]byte{
			legacyPage(t, "a.jpg", "c1", nil),
			legacyPage(t, "b.jpg", "c1", nil),
		}, MetadataSearchDto{Filter: &SearchFilter{}}},
		{"page", [][]byte{
			legacyPage(t, "a.jpg", nil, "2"),
			legacyPage(t, "b.jpg", nil, "2"),
		}, MetadataSearchDto{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, bodies := pagingServer(t, "/api/search/metadata", tc.pages...)
			all, err := CollectAssets(c.SearchAssetPages(context.Background(), tc.filter))
			if !errors.Is(err, ErrRepeatedPage) {
				t.Fatalf("err = %v", err)
			}
			if len(all) != 2 {
				t.Errorf("collected %d assets before the error, want 2", len(all))
			}
			if len(bodies()) != 2 {
				t.Errorf("sent %d requests, want 2", len(bodies()))
			}
		})
	}
}

func TestSearchAssetPagesInvalidNextPage(t *testing.T) {
	for _, next := range []string{"abc", "0", "-1"} {
		c, _ := pagingServer(t, "/api/search/metadata", legacyPage(t, "a.jpg", nil, next))
		_, err := CollectAssets(c.SearchAssetPages(context.Background(), MetadataSearchDto{}))
		var pe *PagingError
		if !errors.Is(err, ErrInvalidNextPage) || !errors.As(err, &pe) || pe.Value != next {
			t.Errorf("nextPage %q: err = %v", next, err)
		}
	}
}

func TestSearchAssetPagesEmptyPageStops(t *testing.T) {
	var page map[string]map[string]any
	_ = json.Unmarshal(legacyPage(t, "x", nil, "2"), &page)
	page["assets"]["items"] = []any{}
	page["assets"]["count"] = 0
	empty, _ := json.Marshal(page)
	c, bodies := pagingServer(t, "/api/search/metadata", empty)
	all, err := CollectAssets(c.SearchAssetPages(context.Background(), MetadataSearchDto{}))
	if err != nil || len(all) != 0 || len(bodies()) != 1 {
		t.Errorf("all = %d, err = %v, requests = %d", len(all), err, len(bodies()))
	}
}

func TestSearchAssetPagesBreakAndRestart(t *testing.T) {
	c, bodies := pagingServer(t, "/api/search/metadata",
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "b.jpg", nil, nil),
		legacyPage(t, "a.jpg", nil, "2"),
		legacyPage(t, "b.jpg", nil, nil),
	)
	pages := c.SearchAssetPages(context.Background(), MetadataSearchDto{})
	for range pages {
		break
	}
	if len(bodies()) != 1 {
		t.Fatalf("requests after break = %d", len(bodies()))
	}
	// Each range starts again from the first page, with no state left over
	// from an earlier one.
	for i := range 2 {
		all, err := CollectAssets(pages)
		if err != nil || len(all) != 2 {
			t.Fatalf("range %d: all = %d, err = %v", i, len(all), err)
		}
	}
	var sent []string
	for _, b := range bodies() {
		sent = append(sent, fmt.Sprint(b["page"]))
	}
	if fmt.Sprint(sent) != "[<nil> <nil> 2 <nil> 2]" {
		t.Errorf("pages sent = %v", sent)
	}
}

func TestSearchAssetPagesEchoedStartCursor(t *testing.T) {
	c, bodies := pagingServer(t, "/api/search/metadata", legacyPage(t, "a.jpg", "start", nil))
	start := "start"
	_, err := CollectAssets(c.SearchAssetPages(context.Background(), MetadataSearchDto{Cursor: &start}))
	if !errors.Is(err, ErrRepeatedPage) || len(bodies()) != 1 {
		t.Errorf("err = %v, requests = %d", err, len(bodies()))
	}
}

func TestSearchSmartPagesFilterOnePageOnOlderServers(t *testing.T) {
	// Immich v3.2 to v3.x answer smart search with filter set with the first
	// page and no next token. The iterator can only stop there.
	c, bodies := pagingServer(t, "/api/search/smart", legacyPage(t, "a.jpg", nil, nil))
	q := "beach"
	all, err := CollectAssets(c.SearchSmartPages(context.Background(), SmartSearchDto{Query: &q, Filter: &SearchFilter{}}))
	if err != nil || len(all) != 1 || len(bodies()) != 1 {
		t.Errorf("all = %d, err = %v, requests = %d", len(all), err, len(bodies()))
	}
}

func TestSearchAssetPagesCanceledContext(t *testing.T) {
	c, bodies := pagingServer(t, "/api/search/metadata")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := CollectAssets(c.SearchAssetPages(ctx, MetadataSearchDto{}))
	if !errors.Is(err, context.Canceled) || len(bodies()) != 0 {
		t.Errorf("err = %v, requests = %d", err, len(bodies()))
	}
}

func jpegServer(t *testing.T, data string) (*Client, *recorder, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv, rec := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte(data))
	})
	return mustClient(t, srv.URL, testKey), rec, &calls
}

func TestDownloadToFile(t *testing.T) {
	want := strings.Repeat("jpegdata", 1000)
	c, rec, _ := jpegServer(t, want)
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	id := openapi_types.UUID{1}
	n, err := c.DownloadToFile(context.Background(), id, path)
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(want)) {
		t.Errorf("n = %d", n)
	}
	got, _ := os.ReadFile(path)
	if string(got) != want {
		t.Errorf("file has %d bytes", len(got))
	}
	if rec.path != "/api/assets/"+id.String()+"/original" {
		t.Errorf("path = %s", rec.path)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the replaced file's 0640", st.Mode().Perm())
	}
	assertOnlyFile(t, dir, "photo.jpg")
}

func TestDownloadToFileNewFileMode(t *testing.T) {
	c, _, _ := jpegServer(t, "data")
	dir := t.TempDir()
	// os.Create applies the umask to 0666; a new download should match it.
	ref, err := os.Create(filepath.Join(dir, "ref"))
	if err != nil {
		t.Fatal(err)
	}
	ref.Close()
	path := filepath.Join(dir, "photo.jpg")
	if _, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, path); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	rst, _ := os.Stat(ref.Name())
	if st.Mode().Perm() != rst.Mode().Perm() {
		t.Errorf("mode = %v, want %v (0666 minus umask)", st.Mode().Perm(), rst.Mode().Perm())
	}
	assertOnlyFile(t, dir, "photo.jpg", "ref")
}

func TestDownloadToFileReplacesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra rights on Windows")
	}
	c, _, _ := jpegServer(t, "new")
	dir := t.TempDir()
	target := filepath.Join(dir, "target.jpg")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "photo.jpg")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, path); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(path); !st.Mode().IsRegular() {
		t.Errorf("path is still %v", st.Mode())
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("path has %q", got)
	}
	if got, _ := os.ReadFile(target); string(got) != "old" {
		t.Errorf("link target changed to %q", got)
	}
}

func TestDownloadToFileCutShort(t *testing.T) {
	srv := newServerNoRead(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("only part"))
		// Returning without the rest makes the client see a short body.
	})
	c := mustClient(t, srv.URL, testKey)
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, path); err == nil {
		t.Fatal("want an error for a cut-off download")
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("existing file changed to %q", got)
	}
	assertOnlyFile(t, dir, "photo.jpg")
}

func TestDownloadToFileCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	srv := newServerNoRead(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("first part"))
		w.(http.Flusher).Flush()
		cancel()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	defer close(release)
	c := mustClient(t, srv.URL, testKey)
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DownloadToFile(ctx, openapi_types.UUID{}, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("existing file changed to %q", got)
	}
	assertOnlyFile(t, dir, "photo.jpg")
}

func TestDownloadToFileAPIError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(404, []byte(`{"message":"Not found","statusCode":404}`)))
	c := mustClient(t, srv.URL, testKey)
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	_, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, path)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Fatalf("err = %v", err)
	}
	assertOnlyFile(t, dir)
}

func TestDownloadToFileNotRegular(t *testing.T) {
	c, _, calls := jpegServer(t, "x")
	dir := t.TempDir()
	if _, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, dir); err == nil {
		t.Fatal("want an error when path is a directory")
	}
	if calls.Load() != 0 {
		t.Errorf("sent %d requests for a bad path, want 0", calls.Load())
	}
	assertOnlyFile(t, dir)
}

func TestDownloadToFileLongName(t *testing.T) {
	c, _, _ := jpegServer(t, "x")
	dir := t.TempDir()
	path := filepath.Join(dir, strings.Repeat("a", 240)+".jpg")
	if _, err := c.DownloadToFile(context.Background(), openapi_types.UUID{}, path); err != nil {
		t.Fatal(err)
	}
}

func assertOnlyFile(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("dir has %v, want %v", got, want)
	}
}
