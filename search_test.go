// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

// searchPage returns testdata/search.json with its one item renamed and the
// given next cursor (nil for the last page).
func searchPage(t *testing.T, name string, next any) []byte {
	t.Helper()
	var page map[string]map[string]any
	if err := json.Unmarshal(fixture(t, "search.json"), &page); err != nil {
		t.Fatal(err)
	}
	item := page["assets"]["items"].([]any)[0].(map[string]any)
	item["originalFileName"] = name
	page["assets"]["nextCursor"] = next
	b, _ := json.Marshal(page)
	return b
}

func TestSearchAll(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var cursors []string
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["isFavorite"] != true || body["size"] != float64(1) {
			t.Errorf("filter not sent on call %d: %v", calls.Load(), body)
		}
		c, _ := body["cursor"].(string)
		mu.Lock()
		cursors = append(cursors, c)
		mu.Unlock()
		n := calls.Add(1)
		var next any
		if n < 3 {
			next = fmt.Sprintf("cursor-%d", n)
		}
		jsonHandler(200, searchPage(t, fmt.Sprintf("IMG_%d.jpg", n), next))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)
	fav, size := true, 1
	filter := MetadataSearchDto{IsFavorite: &fav, Size: &size}
	var names []string
	for a, err := range c.SearchAll(context.Background(), filter) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, a.OriginalFileName)
	}
	if fmt.Sprint(names) != "[IMG_1.jpg IMG_2.jpg IMG_3.jpg]" {
		t.Errorf("names = %v", names)
	}
	mu.Lock()
	if fmt.Sprint(cursors) != "[ cursor-1 cursor-2]" {
		t.Errorf("cursors sent = %q", cursors)
	}
	mu.Unlock()
	if filter.Cursor != nil {
		t.Error("caller's filter was modified")
	}

	// Breaking out stops fetching.
	calls.Store(0)
	for range c.SearchAll(context.Background(), filter) {
		break
	}
	if calls.Load() != 1 {
		t.Errorf("calls after break = %d", calls.Load())
	}
}

func TestSearchAllError(t *testing.T) {
	srv, _ := newServer(t, jsonHandler(401, fixture(t, "error_unauthorized.json")))
	c := mustClient(t, srv.URL, "wrong")
	n := 0
	for _, err := range c.SearchAll(context.Background(), MetadataSearchDto{}) {
		n++
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 {
			t.Errorf("err = %v", err)
		}
	}
	if n != 1 {
		t.Errorf("yielded %d times, want 1", n)
	}

	srv2, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok"))
	})
	c2 := mustClient(t, srv2.URL, testKey)
	for _, err := range c2.SearchAll(context.Background(), MetadataSearchDto{}) {
		if err == nil {
			t.Error("want an error for a non-JSON body")
		}
	}
}
