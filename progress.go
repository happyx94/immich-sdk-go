// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"io"
	"sync"
)

// UploadProgress is how much of one file has been sent.
type UploadProgress struct {
	// Sent is the number of file bytes handed to the HTTP request so far.
	Sent int64
	// Total is the file size, or -1 if it isn't known.
	Total int64
}

// DownloadProgress is how much of one download has arrived.
type DownloadProgress struct {
	// Received is the number of body bytes read from the response so far.
	Received int64
	// Total is the response's Content-Length, or -1 if it isn't known: the
	// server didn't send one, or the transport decompressed the body.
	Total int64
}

// progressBody reports reads of a response body as DownloadProgress.
type progressBody struct {
	io.Reader
	io.Closer
}

func newProgressBody(body io.ReadCloser, total int64, fn func(DownloadProgress)) io.ReadCloser {
	r := newProgressReader(body, total, func(p UploadProgress) {
		if p.Total >= 0 && p.Sent > p.Total {
			p.Total = -1 // more than announced: the length says nothing
		}
		fn(DownloadProgress{Received: p.Sent, Total: p.Total})
	})
	return progressBody{Reader: r, Closer: body}
}

// UploadMissingProgress is a progress update from [Client.UploadMissing].
type UploadMissingProgress struct {
	// Path is the file being sent, as passed in.
	Path string
	// UploadProgress is that file's progress. It starts again from zero when
	// another copy with the same contents is sent after this one failed.
	UploadProgress
	// AllSent is the bytes sent so far for every file in this call that is
	// being sent or was sent. The bytes of an upload that failed are taken
	// out again, so AllSent can go down.
	AllSent int64
	// AllQueued is the total size of the files to send that are known so
	// far. It grows as each batch is checked, and goes down when a file
	// fails for good.
	AllQueued int64
}

// minProgressStep is the smallest gap between two progress calls for one
// file.
const minProgressStep = 256 << 10

// progressReader counts the bytes read from r and reports them: at most once
// per 1% of total (but at least minProgressStep apart), and once more when r
// is fully read.
type progressReader struct {
	r     io.Reader
	total int64
	sent  int64
	last  int64 // sent at the last call, -1 before the first
	step  int64
	fn    func(UploadProgress)
}

func newProgressReader(r io.Reader, total int64, fn func(UploadProgress)) *progressReader {
	return newProgressReaderFrom(r, 0, total, fn)
}

// newProgressReaderFrom is newProgressReader for a stream that continues
// after offset bytes that arrived earlier. Sent counts them too, and total is
// the size including them.
func newProgressReaderFrom(r io.Reader, offset, total int64, fn func(UploadProgress)) *progressReader {
	step := max(total/100, minProgressStep)
	return &progressReader{r: r, total: total, sent: offset, last: -1, step: step, fn: fn}
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.sent += int64(n)
	end := err == io.EOF || (p.total >= 0 && p.sent == p.total)
	if p.sent != p.last && (end || p.sent-max(p.last, 0) >= p.step) {
		p.last = p.sent
		p.fn(UploadProgress{Sent: p.sent, Total: p.total})
	}
	return n, err
}

// progressTracker adds up progress across the uploads of one UploadMissing
// call. Its mutex also serializes OnResult, so the two callbacks never
// overlap.
type progressTracker struct {
	mu     sync.Mutex
	fn     func(UploadMissingProgress)
	sent   int64
	queued int64
}

// queue adds n bytes to AllQueued.
func (t *progressTracker) queue(n int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.queued += n
	t.mu.Unlock()
}

// attempt starts tracking one upload of the file at path. report is passed to
// the upload; undo takes its bytes out of AllSent if it failed, and
// drops any report that comes after it.
func (t *progressTracker) attempt(path string) (report func(UploadProgress), undo func()) {
	if t == nil {
		return nil, func() {}
	}
	var counted int64 // guarded by t.mu
	var undone bool   // guarded by t.mu
	report = func(p UploadProgress) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if undone {
			return // a late read after the upload failed
		}
		t.sent += p.Sent - counted
		counted = p.Sent
		t.fn(UploadMissingProgress{Path: path, UploadProgress: p, AllSent: t.sent, AllQueued: t.queued})
	}
	undo = func() {
		t.mu.Lock()
		t.sent -= counted
		counted = 0
		undone = true
		t.mu.Unlock()
	}
	return report, undo
}
