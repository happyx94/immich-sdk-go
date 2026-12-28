// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

// checkProgress checks a file's progress calls: they only go up, are at least
// a step apart except the last, and the last one covers the whole file.
func checkProgress(t *testing.T, calls []UploadProgress, total int64) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("no progress calls")
	}
	step := max(total/100, minProgressStep)
	var prev int64
	for i, p := range calls {
		if p.Total != total {
			t.Errorf("call %d: Total = %d, want %d", i, p.Total, total)
		}
		if i > 0 && p.Sent <= prev {
			t.Errorf("call %d: Sent went from %d to %d", i, prev, p.Sent)
		}
		if i < len(calls)-1 && p.Sent-prev < step {
			t.Errorf("call %d: only %d bytes after the previous call, step is %d", i, p.Sent-prev, step)
		}
		prev = p.Sent
	}
	if last := calls[len(calls)-1].Sent; last != total {
		t.Errorf("last call: Sent = %d, want %d", last, total)
	}
	if limit := total/step + 1; int64(len(calls)) > limit {
		t.Errorf("%d calls for %d bytes, want at most %d", len(calls), total, limit)
	}
}

func readAllProgress(t *testing.T, r io.Reader, total int64) []UploadProgress {
	t.Helper()
	var calls []UploadProgress
	pr := newProgressReader(r, total, func(p UploadProgress) { calls = append(calls, p) })
	if _, err := io.Copy(io.Discard, pr); err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestProgressReader(t *testing.T) {
	data := bytes.Repeat([]byte{7}, 3<<20+123)
	size := int64(len(data))
	t.Run("known size", func(t *testing.T) {
		checkProgress(t, readAllProgress(t, bytes.NewReader(data), size), size)
	})
	t.Run("odd read sizes", func(t *testing.T) {
		// HalfReader reads half of what is asked, so reads never line up with
		// the step.
		checkProgress(t, readAllProgress(t, iotest.HalfReader(bytes.NewReader(data)), size), size)
	})
	t.Run("large file uses 1 percent", func(t *testing.T) {
		big := int64(100 << 20)
		calls := readAllProgress(t, io.LimitReader(zeroReader{}, big), big)
		checkProgress(t, calls, big)
		if len(calls) < 90 {
			t.Errorf("%d calls for 100 MiB, want about 100", len(calls))
		}
	})
	t.Run("unknown size reports at the end", func(t *testing.T) {
		calls := readAllProgress(t, bytes.NewReader(data), -1)
		last := calls[len(calls)-1]
		if last.Sent != size || last.Total != -1 {
			t.Errorf("last call = %+v", last)
		}
		if len(calls) != int(size/minProgressStep)+1 {
			t.Errorf("%d calls", len(calls))
		}
	})
	t.Run("empty", func(t *testing.T) {
		calls := readAllProgress(t, bytes.NewReader(nil), 0)
		if len(calls) != 1 || calls[0] != (UploadProgress{0, 0}) {
			t.Errorf("calls = %+v", calls)
		}
	})
	t.Run("read error", func(t *testing.T) {
		var calls []UploadProgress
		pr := newProgressReader(failingReader{}, 10, func(p UploadProgress) { calls = append(calls, p) })
		if _, err := io.Copy(io.Discard, pr); err == nil {
			t.Fatal("no error")
		}
		if len(calls) != 0 {
			t.Errorf("calls = %+v", calls)
		}
	})
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUploadProgress(t *testing.T) {
	data := bytes.Repeat([]byte("progress"), 200_000) // 1.6 MB
	var got []byte
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = parseUpload(t, r).data
		jsonHandler(201, fixture(t, "upload_created.json"))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)

	var calls []UploadProgress
	var returned atomic.Bool
	_, err := c.Upload(context.Background(), UploadRequest{
		Data: bytes.NewReader(data), Filename: "a.jpg", Size: int64(len(data)),
		OnProgress: func(p UploadProgress) {
			if returned.Load() {
				t.Error("progress call after Upload returned")
			}
			calls = append(calls, p)
		},
	})
	returned.Store(true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("server got %d bytes", len(got))
	}
	checkProgress(t, calls, int64(len(data)))

	// Without Size the total is unknown.
	calls = nil
	if _, err := c.Upload(context.Background(), UploadRequest{
		Data: bytes.NewReader(data), Filename: "a.jpg",
		OnProgress: func(p UploadProgress) { calls = append(calls, p) },
	}); err != nil {
		t.Fatal(err)
	}
	if last := calls[len(calls)-1]; last.Sent != int64(len(data)) || last.Total != -1 {
		t.Errorf("last call = %+v", last)
	}
}

func TestUploadFileWithProgress(t *testing.T) {
	content := bytes.Repeat([]byte("immich"), 100_000)
	path := filepath.Join(t.TempDir(), "a.jpg")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		parseUpload(t, r)
		jsonHandler(201, fixture(t, "upload_created.json"))(w, r)
	})
	c := mustClient(t, srv.URL, testKey)
	var calls []UploadProgress
	if _, err := c.UploadFileWithProgress(context.Background(), path, func(p UploadProgress) { calls = append(calls, p) }); err != nil {
		t.Fatal(err)
	}
	checkProgress(t, calls, int64(len(content)))
	if _, err := c.UploadFileWithProgress(context.Background(), path, nil); err != nil {
		t.Errorf("nil callback: %v", err)
	}
}

// progressLog records UploadMissing callbacks and fails the test if two of
// them overlap.
type progressLog struct {
	t       *testing.T
	busy    atomic.Bool
	events  []any // UploadMissingProgress or UploadMissingResult, in call order
	perFile map[string][]UploadProgress
}

func newProgressLog(t *testing.T) *progressLog {
	return &progressLog{t: t, perFile: map[string][]UploadProgress{}}
}

func (l *progressLog) enter() {
	if !l.busy.CompareAndSwap(false, true) {
		l.t.Error("callbacks overlap")
	}
}

func (l *progressLog) options(o UploadMissingOptions) *UploadMissingOptions {
	o.OnProgress = func(p UploadMissingProgress) {
		l.enter()
		defer l.busy.Store(false)
		l.events = append(l.events, p)
		l.perFile[p.Path] = append(l.perFile[p.Path], p.UploadProgress)
	}
	o.OnResult = func(r UploadMissingResult) {
		l.enter()
		defer l.busy.Store(false)
		l.events = append(l.events, r)
	}
	return &o
}

func (l *progressLog) last() UploadMissingProgress {
	for i := len(l.events) - 1; i >= 0; i-- {
		if p, ok := l.events[i].(UploadMissingProgress); ok {
			return p
		}
	}
	l.t.Fatal("no progress calls")
	return UploadMissingProgress{}
}

func TestUploadMissingProgress(t *testing.T) {
	lib, c := newFakeLibrary(t)
	big := string(bytes.Repeat([]byte("a"), 700_000))
	_, p := writeFiles(t, map[string]string{
		"known.jpg": "already there",
		"big.jpg":   big,
		"copy.jpg":  big, // same contents: sent once, counted once
		"small.jpg": "small",
		"next.jpg":  string(bytes.Repeat([]byte("n"), 300_000)), // second batch
	})
	lib.known[sha1Hex([]byte("already there"))] = "00000000-0000-4000-8000-0000000000aa"
	paths := []string{p["known.jpg"], p["big.jpg"], p["copy.jpg"], p["small.jpg"], p["next.jpg"]}

	log := newProgressLog(t)
	res, err := c.UploadMissing(context.Background(), paths, log.options(UploadMissingOptions{BatchSize: 4, Concurrency: 3}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res[1:] {
		if r.Status == UploadMissingFailed {
			t.Fatalf("%s: %v", r.Path, r.Err)
		}
	}
	checkProgress(t, log.perFile[p["big.jpg"]], 700_000)
	checkProgress(t, log.perFile[p["small.jpg"]], 5)
	checkProgress(t, log.perFile[p["next.jpg"]], 300_000)
	if n := len(log.perFile[p["known.jpg"]]) + len(log.perFile[p["copy.jpg"]]); n != 0 {
		t.Errorf("%d progress calls for files that were not sent", n)
	}
	want := int64(700_000 + 5 + 300_000)
	if last := log.last(); last.AllSent != want || last.AllQueued != want {
		t.Errorf("last call: AllSent %d, AllQueued %d, want %d", last.AllSent, last.AllQueued, want)
	}
	// AllQueued only knows the first batch until the second one is checked,
	// and a file's progress comes before its result.
	finished := map[string]bool{}
	for _, e := range log.events {
		switch e := e.(type) {
		case UploadMissingProgress:
			if finished[e.Path] {
				t.Errorf("progress for %s after its result", e.Path)
			}
			if e.Path != p["next.jpg"] && e.AllQueued != 700_005 {
				t.Errorf("first batch: AllQueued = %d", e.AllQueued)
			}
			if e.AllSent > e.AllQueued {
				t.Errorf("AllSent %d > AllQueued %d", e.AllSent, e.AllQueued)
			}
		case UploadMissingResult:
			finished[e.Path] = true
		}
	}
}

func TestUploadMissingProgressFailedUpload(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.uploadStatus = 500
	_, p := writeFiles(t, map[string]string{"a.jpg": string(bytes.Repeat([]byte("x"), 600_000))})
	log := newProgressLog(t)
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"]}, log.options(UploadMissingOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	var apiErr *APIError
	if !errors.As(res[0].Err, &apiErr) {
		t.Fatalf("%s %v", res[0].Status, res[0].Err)
	}
	// The body was sent in full before the server said no.
	checkProgress(t, log.perFile[p["a.jpg"]], 600_000)
}

func TestUploadMissingProgressFailedThenOK(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.failUploads = 1
	_, p := writeFiles(t, map[string]string{
		"a.jpg": string(bytes.Repeat([]byte("x"), 600_000)),
		"b.jpg": string(bytes.Repeat([]byte("y"), 300_000)),
	})
	log := newProgressLog(t)
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, log.options(UploadMissingOptions{Concurrency: 1}))
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != UploadMissingFailed || res[1].Status != UploadMissingUploaded {
		t.Fatalf("a: %s %v, b: %s %v", res[0].Status, res[0].Err, res[1].Status, res[1].Err)
	}
	// a.jpg's bytes are taken out of both totals once it fails.
	if last := log.last(); last.Path != p["b.jpg"] || last.AllSent != 300_000 || last.AllQueued != 300_000 {
		t.Errorf("last call = %+v", last)
	}
}

func TestUploadMissingProgressRetriedCopy(t *testing.T) {
	lib, c := newFakeLibrary(t)
	lib.allowBroken = true
	_, p := writeFiles(t, map[string]string{"a.jpg": "short", "b.jpg": "short"})
	// The first upload is of a.jpg; it grows mid-upload, so b.jpg goes up
	// instead.
	var grown atomic.Bool
	grow := func(_ context.Context, req *http.Request) error {
		if req.URL.Path != "/api/assets" || !grown.CompareAndSwap(false, true) {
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
	log := newProgressLog(t)
	res, err := c.UploadMissing(context.Background(), []string{p["a.jpg"], p["b.jpg"]}, log.options(UploadMissingOptions{}), grow)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != UploadMissingFailed || res[1].Status != UploadMissingUploaded {
		t.Fatalf("a: %s %v, b: %s %v", res[0].Status, res[0].Err, res[1].Status, res[1].Err)
	}
	// Whatever a.jpg got to send before failing is not counted twice.
	if last := log.last(); last.Path != p["b.jpg"] || last.AllSent != 5 || last.AllQueued != 5 {
		t.Errorf("last call = %+v", last)
	}
}

func TestProgressTrackerUndo(t *testing.T) {
	var got []UploadMissingProgress
	tr := &progressTracker{fn: func(p UploadMissingProgress) { got = append(got, p) }}
	tr.queue(100)
	report, undo := tr.attempt("a")
	report(UploadProgress{Sent: 60, Total: 100})
	undo() // the copy failed after 60 bytes
	// A late read after the undo is dropped.
	report(UploadProgress{Sent: 100, Total: 100})
	tr.queue(-100)
	tr.queue(100) // as if the next batch queued it again
	report2, _ := tr.attempt("b")
	report2(UploadProgress{Sent: 100, Total: 100})
	if len(got) != 2 || got[0].AllSent != 60 || got[1].AllSent != 100 || got[1].AllQueued != 100 {
		t.Errorf("got %+v", got)
	}
	// A nil tracker is a no-op.
	var none *progressTracker
	none.queue(1)
	if r, u := none.attempt("a"); r != nil {
		t.Error("nil tracker returned a report func")
	} else {
		u()
	}
}
