// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"path/filepath"
	"testing"
)

func TestUploadMissingDryRun(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, p := writeFiles(t, map[string]string{
		"a.jpg": "already there",
		"b.jpg": "new file b",
		"d.jpg": "new file b", // same bytes as b
		"r.jpg": "rejected",
	})
	lib.known[sha1Hex([]byte("already there"))] = "00000000-0000-4000-8000-0000000000aa"
	rejected := sha1Hex([]byte("rejected"))
	lib.override = func(item AssetBulkUploadCheckItem) (AssetBulkUploadCheckResult, bool) {
		if item.Checksum != rejected {
			return AssetBulkUploadCheckResult{}, false
		}
		reason := AssetRejectReasonUnsupportedFormat
		return AssetBulkUploadCheckResult{Id: item.Id, Action: AssetUploadActionReject, Reason: &reason}, true
	}

	paths := []string{p["a.jpg"], p["b.jpg"], p["d.jpg"], filepath.Join(dir, "missing.jpg"), p["r.jpg"]}
	var results, progress int
	res, err := c.UploadMissing(context.Background(), paths, &UploadMissingOptions{
		DryRun:     true,
		OnResult:   func(UploadMissingResult) { results++ },
		OnProgress: func(UploadMissingProgress) { progress++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []UploadMissingStatus{UploadMissingSkipped, UploadMissingWouldUpload, UploadMissingWouldUpload, UploadMissingFailed, UploadMissingFailed}
	for i, w := range want {
		if res[i].Status != w {
			t.Errorf("%s: status %s, want %s (err %v)", filepath.Base(paths[i]), res[i].Status, w, res[i].Err)
		}
	}
	if res[0].AssetID.String() != "00000000-0000-4000-8000-0000000000aa" {
		t.Errorf("a: %+v", res[0])
	}
	sum := sha1Hex([]byte("new file b"))
	for _, r := range res[1:3] {
		if r.Checksum != sum || r.AssetID != (UUID{}) || r.Err != nil {
			t.Errorf("would-upload result %+v", r)
		}
	}
	if len(lib.uploads) != 0 {
		t.Fatalf("dry run sent %d uploads", len(lib.uploads))
	}
	if len(lib.checks) != 1 {
		t.Fatalf("%d checks, want 1", len(lib.checks))
	}
	if results != len(paths) || progress != 0 {
		t.Errorf("OnResult %d calls, OnProgress %d calls", results, progress)
	}
}

func TestUploadDirDryRun(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, _ := writeFiles(t, map[string]string{"a.jpg": "already there", "b.png": "new", "c.txt": "not media"})
	lib.known[sha1Hex([]byte("already there"))] = "00000000-0000-4000-8000-0000000000aa"
	res, err := c.UploadDir(context.Background(), dir, nil, &UploadMissingOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Status != UploadMissingSkipped || res[1].Status != UploadMissingWouldUpload {
		t.Fatalf("results = %+v", res)
	}
	if len(lib.uploads) != 0 {
		t.Fatalf("dry run sent %d uploads", len(lib.uploads))
	}
}

func TestUploadMissingDryRunBatches(t *testing.T) {
	lib, c := newFakeLibrary(t)
	dir, p := writeFiles(t, map[string]string{
		"1.jpg": "already there",
		"2.jpg": "new two",
		"3.jpg": "new three",
		"5.jpg": "new five",
	})
	lib.known[sha1Hex([]byte("already there"))] = "00000000-0000-4000-8000-0000000000aa"
	paths := []string{p["1.jpg"], p["2.jpg"], p["3.jpg"], filepath.Join(dir, "4.jpg"), p["5.jpg"]}
	index := map[string]int{}
	for i, path := range paths {
		index[path] = i
	}
	var order []int
	res, err := c.UploadMissing(context.Background(), paths, &UploadMissingOptions{
		DryRun:    true,
		BatchSize: 2,
		OnResult:  func(r UploadMissingResult) { order = append(order, index[r.Path]) },
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []UploadMissingStatus{UploadMissingSkipped, UploadMissingWouldUpload, UploadMissingWouldUpload, UploadMissingFailed, UploadMissingWouldUpload}
	for i, w := range want {
		if res[i].Status != w {
			t.Errorf("%s: status %s, want %s (err %v)", filepath.Base(paths[i]), res[i].Status, w, res[i].Err)
		}
	}
	if len(lib.uploads) != 0 {
		t.Fatalf("dry run sent %d uploads", len(lib.uploads))
	}
	if len(lib.checks) != 3 {
		t.Fatalf("%d checks, want 3", len(lib.checks))
	}
	if len(order) != len(paths) {
		t.Fatalf("OnResult called %d times", len(order))
	}
	for i := 1; i < len(order); i++ {
		if order[i]/2 < order[i-1]/2 {
			t.Fatalf("results went back to an earlier batch: %v", order)
		}
	}
}
