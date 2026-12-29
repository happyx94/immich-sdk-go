// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// UploadMissingStatus says what happened to one file in [Client.UploadMissing].
type UploadMissingStatus string

const (
	// UploadMissingUploaded means the file was sent and stored as a new asset.
	UploadMissingUploaded UploadMissingStatus = "uploaded"
	// UploadMissingSkipped means the server already had a file with the same
	// checksum, so it was not sent. AssetID is the existing asset.
	UploadMissingSkipped UploadMissingStatus = "skipped"
	// UploadMissingFailed means the file could not be read, checked or
	// uploaded. Err says why.
	UploadMissingFailed UploadMissingStatus = "failed"
	// UploadMissingWouldUpload is only used with
	// [UploadMissingOptions.DryRun]: the server said it would take the file,
	// so a real run would send it. AssetID is empty.
	UploadMissingWouldUpload UploadMissingStatus = "would-upload"
)

// UploadMissingResult is the outcome for one path passed to
// [Client.UploadMissing].
type UploadMissingResult struct {
	// Path is the path as passed in.
	Path string
	// Checksum is the file's SHA-1, hex encoded. Empty if the file could not
	// be read.
	Checksum string
	// Status is what happened to the file.
	Status UploadMissingStatus
	// AssetID is the new asset for UploadMissingUploaded and the existing one
	// for UploadMissingSkipped. Empty otherwise.
	AssetID UUID
	// IsTrashed is true when the file was skipped because of an asset that is
	// in the trash. Restore it to see it again; the file was not sent. It is
	// always false when the server only spotted the duplicate during the
	// upload, after the check said the file was new.
	IsTrashed bool
	// Err is set for UploadMissingFailed.
	Err error
}

// UploadMissingOptions configures [Client.UploadMissing]. The zero value uses
// the defaults.
type UploadMissingOptions struct {
	// BatchSize is how many files are hashed and checked with one
	// bulk-upload-check request. Default 500.
	BatchSize int
	// Concurrency is how many files are uploaded at the same time. Default 2.
	Concurrency int
	// OnResult, if set, is called once per path as soon as its result is
	// known, for progress reporting. Calls never overlap, and every result of
	// a batch comes before any result of the next one. If OnProgress is
	// set, a slow OnResult also holds up the uploads.
	OnResult func(UploadMissingResult)
	// OnProgress, if set, is called as files are sent, for progress
	// reporting: for each upload at most once per 1% of the file (and at
	// least 256 KiB apart), plus once when the file has been read to the end.
	// Calls never overlap each other or OnResult calls, so keep both quick: a
	// slow callback holds up the uploads. A file's progress calls all come
	// before its result.
	OnProgress func(UploadMissingProgress)
	// DryRun hashes the files and asks the server which ones it already has,
	// but sends nothing. Files a real run would upload get status
	// UploadMissingWouldUpload; skipped and failed files are reported as
	// usual. Identical files all get UploadMissingWouldUpload, whether they are
	// in the same batch or in different batches, although a real run would
	// send one copy and skip the rest. OnResult is
	// still called for every file; OnProgress is never called, since no file
	// is sent.
	DryRun bool
}

// UploadRejectedError is returned in [UploadMissingResult.Err] when the bulk
// upload check rejects a file for a reason other than being a duplicate, or
// leaves it out of its answer.
type UploadRejectedError struct {
	Path string
	// Reason is the server's reason, such as "unsupported-format", or
	// "no result" if the server did not answer for this file.
	Reason string
}

func (e *UploadRejectedError) Error() string {
	return fmt.Sprintf("immich: upload check rejected %s: %s", e.Path, e.Reason)
}

// FileChangedError is returned when a file changes between being hashed and
// being uploaded, or while it is being uploaded. Uploading it anyway would
// send content that doesn't match the checksum the server was given.
type FileChangedError struct {
	Path string
}

func (e *FileChangedError) Error() string {
	return fmt.Sprintf("immich: %s changed while being uploaded", e.Path)
}

// UploadMissing uploads the files at paths that the server doesn't have yet.
//
// It works in batches: it hashes each file (SHA-1, streamed), asks the server
// which checksums it already has with one bulk-upload-check request, and then
// uploads only the rest, Concurrency at a time. Files the server has are not
// sent at all, which is what makes this cheaper than calling [Client.UploadFile]
// on every file. Identical files in the same batch are sent once; the others
// are reported as skipped with that asset's id. The next batch is hashed
// while the current one is checked and uploaded, so at most two batches are
// held in memory and the disk and network stay busy at the same time. Results
// still come batch by batch: a file in the next batch that can't be read is
// reported when that batch starts.
//
// Each file is checked again just before it is sent (size, modification time
// and identity); if it changed after it was hashed, or changes while it is
// sent, its result is a [*FileChangedError] and the rest carry on. Uploads use
// the file's modification time for both timestamps, as [Client.UploadFile]
// does.
//
// The returned slice has one result per path, in the same order. Problems with
// single files are reported in their result, not as the error. The error is
// non-nil only when ctx ends early; files not finished by then have status
// UploadMissingFailed with ctx's error. That includes read errors in a batch
// that had not started yet.
//
// With [UploadMissingOptions.DryRun] set, files are hashed and checked but not
// sent; see that field.
func (c *Client) UploadMissing(ctx context.Context, paths []string, opts *UploadMissingOptions, reqEditors ...RequestEditorFn) ([]UploadMissingResult, error) {
	return c.uploadMissing(ctx, paths, opts, hashFile, reqEditors)
}

func (c *Client) uploadMissing(ctx context.Context, paths []string, opts *UploadMissingOptions, hash hashFunc, reqEditors []RequestEditorFn) ([]UploadMissingResult, error) {
	var o UploadMissingOptions
	if opts != nil {
		o = *opts
	}
	if o.BatchSize <= 0 {
		o.BatchSize = 500
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 2
	}

	var tracker *progressTracker
	if o.OnProgress != nil {
		tracker = &progressTracker{fn: o.OnProgress}
	}
	results := make([]UploadMissingResult, len(paths))
	done := make([]bool, len(paths))
	record := func(i int, r UploadMissingResult) {
		results[i], done[i] = r, true
		if o.OnResult != nil {
			if tracker != nil {
				tracker.mu.Lock()
				defer tracker.mu.Unlock()
			}
			o.OnResult(r)
		}
	}

	c.uploadMissingBatches(ctx, paths, o, hash, tracker, record, reqEditors)

	var err error
	for i, p := range paths {
		if !done[i] {
			err = ctx.Err()
			results[i] = UploadMissingResult{Path: p, Status: UploadMissingFailed, Err: err}
		}
	}
	return results, err
}

// hashedFile is a file hashed for UploadMissing, with the stat taken at that
// time.
type hashedFile struct {
	index    int
	path     string
	checksum string
	info     os.FileInfo
}

// hashFunc hashes one file for UploadMissing. Tests swap it to control timing.
type hashFunc func(ctx context.Context, path string) (string, os.FileInfo, error)

// hashedBatch is one batch of UploadMissing after hashing. Files with the same
// checksum form one group, in input order.
type hashedBatch struct {
	groups map[string][]hashedFile
	order  []string
	// failed holds the files that could not be hashed, in input order.
	failed []hashFailure
	// complete is false when ctx ended before every file was hashed.
	complete bool
}

type hashFailure struct {
	index int
	err   error
}

// uploadMissingBatches runs the batches. While one batch is checked and
// uploaded, the next one is hashed, so at most two batches are held at once.
// Results are recorded from this goroutine only, batch by batch.
func (c *Client) uploadMissingBatches(ctx context.Context, paths []string, o UploadMissingOptions, hash hashFunc, tracker *progressTracker, record func(int, UploadMissingResult), reqEditors []RequestEditorFn) {
	if len(paths) == 0 {
		return
	}
	// The hash-ahead goroutine gets its own context so it stops promptly on
	// any early return, including a panic in OnResult.
	hashCtx, cancelHash := context.WithCancel(ctx)
	defer cancelHash()
	cur := hashBatch(ctx, paths, 0, min(o.BatchSize, len(paths)), hash)
	for start := 0; start < len(paths); start += o.BatchSize {
		var next chan hashedBatch
		if ns := start + o.BatchSize; ns < len(paths) && ctx.Err() == nil {
			next = make(chan hashedBatch, 1)
			go func() { next <- hashBatch(hashCtx, paths, ns, min(ns+o.BatchSize, len(paths)), hash) }()
		}
		c.uploadMissingBatch(ctx, paths, cur, o, tracker, record, reqEditors)
		if next == nil {
			return
		}
		// Wait even when ctx has ended, so the hashing goroutine is gone
		// before UploadMissing returns.
		cur = <-next
		if ctx.Err() != nil {
			return
		}
	}
}

// hashBatch hashes paths[start:end]. It records nothing; the batch's
// failures are reported when the batch is processed.
func hashBatch(ctx context.Context, paths []string, start, end int, hash hashFunc) hashedBatch {
	b := hashedBatch{groups: map[string][]hashedFile{}}
	for i := start; i < end; i++ {
		if ctx.Err() != nil {
			return b
		}
		sum, info, err := hash(ctx, paths[i])
		if err != nil {
			if ctx.Err() != nil {
				return b
			}
			b.failed = append(b.failed, hashFailure{i, err})
			continue
		}
		if _, ok := b.groups[sum]; !ok {
			b.order = append(b.order, sum)
		}
		b.groups[sum] = append(b.groups[sum], hashedFile{index: i, path: paths[i], checksum: sum, info: info})
	}
	b.complete = true
	return b
}

func (c *Client) uploadMissingBatch(ctx context.Context, paths []string, b hashedBatch, o UploadMissingOptions, tracker *progressTracker, record func(int, UploadMissingResult), reqEditors []RequestEditorFn) {
	fail := func(i int, checksum string, err error) {
		record(i, UploadMissingResult{Path: paths[i], Checksum: checksum, Status: UploadMissingFailed, Err: err})
	}
	if !b.complete || ctx.Err() != nil {
		return // everything left is reported as cancelled
	}
	for _, f := range b.failed {
		fail(f.index, "", f.err)
	}
	groups, order := b.groups, b.order
	if len(order) == 0 {
		return
	}

	// Check. The checksum doubles as the item id, since it is unique here.
	items := make([]AssetBulkUploadCheckItem, len(order))
	for i, sum := range order {
		items[i] = AssetBulkUploadCheckItem{Id: sum, Checksum: sum}
	}
	resp, err := c.CheckBulkUploadWithResponse(ctx, AssetBulkUploadCheckDto{Assets: items}, reqEditors...)
	if err == nil {
		err = CheckResponse(resp, nil)
	}
	if err == nil && resp.JSON200 == nil {
		err = errors.New("immich: bulk upload check returned no results")
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		for _, sum := range order {
			for _, f := range groups[sum] {
				fail(f.index, sum, err)
			}
		}
		return
	}
	answers := make(map[string]AssetBulkUploadCheckResult, len(resp.JSON200.Results))
	for _, r := range resp.JSON200.Results {
		if _, seen := answers[r.Id]; !seen {
			answers[r.Id] = r
		}
	}

	var toUpload [][]hashedFile
	for _, sum := range order {
		group := groups[sum]
		a, ok := answers[sum]
		switch {
		case !ok:
			for _, f := range group {
				fail(f.index, sum, &UploadRejectedError{Path: f.path, Reason: "no result"})
			}
		case a.Action == AssetUploadActionAccept:
			toUpload = append(toUpload, group)
		case a.Reason != nil && *a.Reason == AssetRejectReasonDuplicate && a.AssetId != nil:
			trashed := a.IsTrashed != nil && *a.IsTrashed
			for _, f := range group {
				record(f.index, UploadMissingResult{Path: f.path, Checksum: sum, Status: UploadMissingSkipped, AssetID: *a.AssetId, IsTrashed: trashed})
			}
		default:
			reason := "rejected"
			if a.Reason != nil {
				reason = string(*a.Reason)
			}
			for _, f := range group {
				fail(f.index, sum, &UploadRejectedError{Path: f.path, Reason: reason})
			}
		}
	}

	if o.DryRun {
		for _, g := range toUpload {
			sum := g[0].checksum
			for _, f := range g {
				record(f.index, UploadMissingResult{Path: f.path, Checksum: sum, Status: UploadMissingWouldUpload})
			}
		}
		return
	}

	// One upload per group, so each group's size counts once.
	var queued int64
	for _, g := range toUpload {
		queued += g[0].info.Size()
	}
	tracker.queue(queued)

	// Upload, concurrency groups at a time. Results are recorded from this
	// goroutine so OnResult calls never overlap.
	type groupResult struct {
		files   []hashedFile
		results []UploadMissingResult
	}
	jobs := make(chan []hashedFile)
	out := make(chan groupResult)
	var wg sync.WaitGroup
	for range min(o.Concurrency, len(toUpload)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for group := range jobs {
				out <- groupResult{group, c.uploadGroup(ctx, group, tracker, reqEditors)}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i, g := range toUpload {
			select {
			case jobs <- g:
			case <-ctx.Done():
				// Groups that never started won't be sent.
				var left int64
				for _, g := range toUpload[i:] {
					left += g[0].info.Size()
				}
				tracker.queue(-left)
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(out)
	}()
	for gr := range out {
		for i, r := range gr.results {
			if r.Status == UploadMissingFailed && ctx.Err() != nil && errors.Is(r.Err, ctx.Err()) {
				continue // reported with the other unfinished files
			}
			record(gr.files[i].index, r)
		}
	}
}

// uploadGroup uploads the first file of a group of identical files and
// reports the others as skipped. If a copy can't be read or changed since it
// was hashed, the next copy is tried. Any other error fails the whole group,
// since sending the same bytes again would most likely fail the same way.
//
// For progress, the group counts as one file of the first copy's size: it is
// taken out of AllQueued only when no copy got through.
func (c *Client) uploadGroup(ctx context.Context, group []hashedFile, tracker *progressTracker, reqEditors []RequestEditorFn) []UploadMissingResult {
	results := make([]UploadMissingResult, len(group))
	sent := false
	defer func() {
		if !sent {
			tracker.queue(-group[0].info.Size())
		}
	}()
	for i, f := range group {
		if err := ctx.Err(); err != nil {
			for j := i; j < len(group); j++ {
				results[j] = UploadMissingResult{Path: group[j].path, Checksum: f.checksum, Status: UploadMissingFailed, Err: err}
			}
			return results
		}
		report, undo := tracker.attempt(f.path)
		res, err := c.uploadHashed(ctx, f, report, reqEditors)
		if err != nil {
			undo()
			results[i] = UploadMissingResult{Path: f.path, Checksum: f.checksum, Status: UploadMissingFailed, Err: err}
			if localFileError(err) {
				continue
			}
			for j := i + 1; j < len(group); j++ {
				results[j] = UploadMissingResult{Path: group[j].path, Checksum: f.checksum, Status: UploadMissingFailed, Err: err}
			}
			return results
		}
		sent = true
		// A duplicate here means someone else uploaded the same file after the check.
		status := UploadMissingUploaded
		if res.Status == AssetMediaStatusDuplicate {
			status = UploadMissingSkipped
		}
		results[i] = UploadMissingResult{Path: f.path, Checksum: f.checksum, Status: status, AssetID: res.Id}
		for j := i + 1; j < len(group); j++ {
			results[j] = UploadMissingResult{Path: group[j].path, Checksum: f.checksum, Status: UploadMissingSkipped, AssetID: res.Id}
		}
		return results
	}
	return results
}

// localFileError reports whether err is about this copy of the file (gone,
// unreadable, changed) rather than the server or the network.
func localFileError(err error) bool {
	var changed *FileChangedError
	var pathErr *fs.PathError
	return errors.As(err, &changed) || errors.As(err, &pathErr)
}

// hashFile returns the hex SHA-1 of the regular file at path and its stat.
func hashFile(ctx context.Context, path string) (string, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("immich: %s is not a regular file", path)
	}
	h := sha1.New()
	n, err := io.Copy(h, &exactReader{r: ctxReader{ctx, f}, left: info.Size(), path: path})
	if err != nil {
		return "", nil, err
	}
	if n != info.Size() {
		return "", nil, &FileChangedError{Path: path}
	}
	return hex.EncodeToString(h.Sum(nil)), info, nil
}

// uploadHashed uploads a file hashed by hashFile, refusing it if it changed
// since. onProgress, if set, gets the file's progress with Total set to its
// size.
func (c *Client) uploadHashed(ctx context.Context, hf hashedFile, onProgress func(UploadProgress), reqEditors []RequestEditorFn) (*AssetMediaResponseDto, error) {
	f, err := os.Open(hf.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !unchanged(hf.info, info) {
		return nil, &FileChangedError{Path: hf.path}
	}
	var data io.Reader = &exactReader{r: f, left: info.Size(), path: hf.path}
	if onProgress != nil {
		data = newProgressReader(data, info.Size(), onProgress)
	}
	return c.Upload(ctx, UploadRequest{
		Data:           data,
		Filename:       filepath.Base(hf.path),
		FileCreatedAt:  info.ModTime(),
		FileModifiedAt: info.ModTime(),
		Checksum:       hf.checksum,
	}, reqEditors...)
}

// unchanged reports whether b is the same file as a, with the same size and
// modification time.
func unchanged(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// exactReader reads exactly left bytes from r. It fails with a
// *FileChangedError if r ends early or has more.
type exactReader struct {
	r    io.Reader
	left int64
	path string
}

func (e *exactReader) Read(p []byte) (int, error) {
	if e.left == 0 {
		var one [1]byte
		for {
			n, err := e.r.Read(one[:])
			if n > 0 {
				return 0, &FileChangedError{Path: e.path}
			}
			if err == io.EOF {
				return 0, io.EOF
			}
			if err != nil {
				return 0, err
			}
		}
	}
	if int64(len(p)) > e.left {
		p = p[:e.left]
	}
	n, err := e.r.Read(p)
	e.left -= int64(n)
	if err == io.EOF && e.left > 0 {
		return n, &FileChangedError{Path: e.path}
	}
	return n, err
}

// ctxReader stops reading once ctx is done, so hashing a large file can be
// cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
