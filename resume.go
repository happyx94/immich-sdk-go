// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// ResumableDownloadOptions configures [Client.ResumableDownload]. The zero
// value downloads the original file.
type ResumableDownloadOptions struct {
	// Video downloads the asset's playback video instead of the original
	// file, as [Client.VideoPlayback] does.
	Video bool
	// Edited asks for the edited version of the original, if the asset has
	// edits. Nil leaves it to the server. Ignored when Video is set, and in
	// effect through a shared link, which always gets the edited version.
	Edited *bool
	// SharedLinkKey and SharedLinkSlug make the requests as a shared link,
	// as described for [DownloadOptions]. Immich then serves the edited
	// version of the original and needs a link that allows downloads for
	// it. Ranges work the same way, so the download can be resumed through
	// the link. Empty values send no link. The key goes in the query string,
	// so a transport error's URL contains it; it is not written to the .meta
	// file.
	SharedLinkKey  string
	SharedLinkSlug string
	// OnProgress, if set, is called as data arrives, the same way as for
	// [Client.DownloadWithProgress], except that Received starts at the bytes
	// already on disk and Total is the size of the whole file (or -1).
	OnProgress func(DownloadProgress)
}

// IncompleteDownloadError is returned by [Client.ResumableDownload] when the
// server announced a size and the file ended up a different size. The partial
// file is removed.
type IncompleteDownloadError struct {
	Expected int64 // the size the server announced
	Received int64 // the size of the file that was written
}

func (e *IncompleteDownloadError) Error() string {
	return fmt.Sprintf("immich: download ended with %d of %d bytes", e.Received, e.Expected)
}

// ResumableDownload writes an asset's original file, or its playback video
// with opts.Video, to path, and can pick up where an earlier call left off.
// It returns the size of the finished file.
//
// Data goes to path+".part" and the response's validator (its ETag, or
// Last-Modified if there is none) to path+".part.meta". If the download fails
// or ctx is cancelled, both files stay, and the next call for the same path
// asks only for the rest, with a Range request and If-Range set to that
// validator. A 206 answer whose Content-Range matches the partial file is
// appended. A 200 answer (the file changed on the server, or it ignored the
// range) starts the file over. Once complete, the size is checked against the
// server's, the file is renamed to path, and the .meta file is removed.
//
// If the server sends no validator, a failed download is removed instead of
// kept, since there is no safe way to resume it. Immich serves originals and
// playback videos with an ETag and supports ranges for both. Thumbnails are
// not covered: Immich may redirect them, and they are small.
//
// Requests ask for an unencoded body (Accept-Encoding: identity), so byte
// offsets always refer to the file itself. A body the server encodes anyway
// is downloaded but not kept for resuming.
//
// path is treated as in [Client.DownloadToFile]: its directory must exist,
// a replaced file keeps its mode, and a symlink is replaced, not followed.
// Don't run two calls for the same path at once.
func (c *Client) ResumableDownload(ctx context.Context, id openapi_types.UUID, path string, opts *ResumableDownloadOptions, reqEditors ...RequestEditorFn) (n int64, err error) {
	var o ResumableDownloadOptions
	if opts != nil {
		o = *opts
	}
	keepMode, replacing, err := checkDestination(path)
	if err != nil {
		return 0, err
	}
	part, metaPath := path+".part", path+".part.meta"

	key := resumeKey(id, &o)
	resume := readResumeState(part, metaPath, key)
	n, done, err := c.resumeAttempt(ctx, id, &o, part, metaPath, key, resume, reqEditors)
	if err == nil && !done {
		// The partial file didn't line up with what the server sent. Drop it
		// and start over without a range.
		os.Remove(part)
		os.Remove(metaPath)
		n, _, err = c.resumeAttempt(ctx, id, &o, part, metaPath, key, resumeState{}, reqEditors)
	}
	if err != nil {
		return n, err
	}
	if replacing {
		if err := os.Chmod(part, keepMode); err != nil {
			return n, err
		}
	}
	if err := os.Rename(part, path); err != nil {
		return n, err
	}
	os.Remove(metaPath)
	return n, nil
}

// resumeState is what is known about a partial download on disk.
type resumeState struct {
	offset    int64  // bytes in the .part file
	validator string // the If-Range value to send
	total     int64  // the full size from the first response, or -1
}

func (s resumeState) ok() bool { return s.offset > 0 && s.validator != "" }

const resumeMetaHeader = "immich-resume 1"

// resumeKey names what is being downloaded, so a partial file is only resumed
// by a call for the same asset and version.
func resumeKey(id openapi_types.UUID, o *ResumableDownloadOptions) string {
	switch {
	case o.Video:
		return id.String() + " playback"
	case o.SharedLinkKey != "" || o.SharedLinkSlug != "":
		// A shared link always gets the edited version, whatever Edited says.
		return id.String() + " original shared"
	case o.Edited == nil:
		return id.String() + " original"
	default:
		return id.String() + " original edited=" + strconv.FormatBool(*o.Edited)
	}
}

// readResumeState reads the .part and .meta files. Anything unexpected means
// there is nothing to resume.
func readResumeState(part, metaPath, key string) resumeState {
	st, err := os.Lstat(part)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		return resumeState{}
	}
	b, err := os.ReadFile(metaPath)
	if err != nil || len(b) > 4096 {
		return resumeState{}
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) != 4 || lines[0] != resumeMetaHeader || lines[1] != key || lines[2] == "" {
		return resumeState{}
	}
	total, err := strconv.ParseInt(lines[3], 10, 64)
	if err != nil || total < -1 || (total >= 0 && st.Size() > total) {
		return resumeState{}
	}
	return resumeState{offset: st.Size(), validator: lines[2], total: total}
}

func writeResumeMeta(metaPath, key, validator string, total int64) error {
	return os.WriteFile(metaPath, []byte(resumeMetaHeader+"\n"+key+"\n"+validator+"\n"+strconv.FormatInt(total, 10)+"\n"), 0o666)
}

// resumeAttempt makes one request. done is false, with a nil error, when the
// partial file must be discarded and the download started over.
func (c *Client) resumeAttempt(ctx context.Context, id openapi_types.UUID, o *ResumableDownloadOptions, part, metaPath, key string, rs resumeState, reqEditors []RequestEditorFn) (n int64, done bool, err error) {
	editors := append(append([]RequestEditorFn(nil), reqEditors...), func(_ context.Context, req *http.Request) error {
		req.Header.Set("Accept-Encoding", "identity")
		if rs.ok() {
			req.Header.Set("Range", "bytes="+strconv.FormatInt(rs.offset, 10)+"-")
			req.Header.Set("If-Range", rs.validator)
		}
		return nil
	})
	var resp *http.Response
	linkKey, linkSlug := nonEmpty(o.SharedLinkKey), nonEmpty(o.SharedLinkSlug)
	if o.Video {
		var params *PlayAssetVideoParams
		if linkKey != nil || linkSlug != nil {
			params = &PlayAssetVideoParams{Key: linkKey, Slug: linkSlug}
		}
		resp, err = c.PlayAssetVideo(ctx, id, params, editors...)
	} else {
		var params *DownloadAssetParams
		if o.Edited != nil || linkKey != nil || linkSlug != nil {
			params = &DownloadAssetParams{Edited: o.Edited, Key: linkKey, Slug: linkSlug}
		}
		resp, err = c.DownloadAsset(ctx, id, params, editors...)
	}
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()

	offset, total := int64(0), resp.ContentLength
	switch {
	case resp.StatusCode == http.StatusPartialContent && rs.ok():
		start, end, size, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != rs.offset || end != size-1 || (rs.total >= 0 && size != rs.total) || encoded(resp) {
			return 0, false, nil
		}
		offset, total = start, size
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && rs.ok():
		// The partial file may already hold everything, for example if an
		// earlier call stopped just before the rename.
		if size, ok := parseUnsatisfiedRange(resp.Header.Get("Content-Range")); ok && size == rs.offset && size == rs.total {
			reportDownload(o.OnProgress, rs.offset, size)
			return rs.offset, true, nil
		}
		return 0, false, nil
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		if resp.StatusCode == http.StatusPartialContent {
			// A range we didn't ask for.
			return 0, true, newAPIError(resp.StatusCode, nil)
		}
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return 0, true, newAPIError(resp.StatusCode, body)
	}

	validator := resp.Header.Get("ETag")
	if validator == "" {
		validator = resp.Header.Get("Last-Modified")
	}
	if validator == "" && offset > 0 {
		// A proxy may drop the header on a 206. The If-Range check passed, so
		// the saved one still holds.
		validator = rs.validator
	}
	if encoded(resp) {
		validator, total = "", -1
	}

	f, err := openPart(part, offset)
	if err != nil {
		return 0, true, err
	}
	keep := false
	defer func() {
		if err != nil && !keep {
			os.Remove(part)
			os.Remove(metaPath)
		}
	}()
	if offset == 0 {
		os.Remove(metaPath)
		if validator != "" {
			if err = writeResumeMeta(metaPath, key, validator, total); err != nil {
				f.Close()
				return 0, true, err
			}
		}
	}

	var body io.Reader = resp.Body
	if o.OnProgress != nil {
		body = newProgressReaderFrom(resp.Body, offset, total, func(p UploadProgress) {
			if p.Total >= 0 && p.Sent > p.Total {
				p.Total = -1
			}
			o.OnProgress(DownloadProgress{Received: p.Sent, Total: p.Total})
		})
	}
	w := bufio.NewWriterSize(f, 256<<10)
	written, err := io.Copy(w, body)
	if ferr := w.Flush(); err == nil {
		err = ferr
	}
	n = offset + written
	if err != nil {
		// Keep what arrived for the next call, if it can be resumed.
		keep = validator != ""
		f.Close()
		return n, true, err
	}
	if total >= 0 && n != total {
		// Short is resumable; more than the server announced is not.
		keep = validator != "" && n < total
		f.Close()
		return n, true, &IncompleteDownloadError{Expected: total, Received: n}
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return n, true, err
	}
	if err = f.Close(); err != nil {
		return n, true, err
	}
	return n, true, nil
}

// openPart opens the .part file for writing at offset, dropping anything after
// it. A .part that isn't a regular file is removed first.
func openPart(part string, offset int64) (*os.File, error) {
	if st, err := os.Lstat(part); err == nil && !st.Mode().IsRegular() {
		if offset > 0 {
			return nil, &fs.PathError{Op: "download", Path: part, Err: errors.New("not a regular file")}
		}
		if err := os.Remove(part); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE, 0o666)
	if err != nil {
		return nil, err
	}
	if err := f.Truncate(offset); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func reportDownload(fn func(DownloadProgress), received, total int64) {
	if fn != nil {
		fn(DownloadProgress{Received: received, Total: total})
	}
}

// parseContentRange parses "bytes start-end/size" with a known size.
func parseContentRange(s string) (start, end, size int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(s), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	rng, sz, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	a, b, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err1, err2, err3 error
	start, err1 = strconv.ParseInt(a, 10, 64)
	end, err2 = strconv.ParseInt(b, 10, 64)
	size, err3 = strconv.ParseInt(sz, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || start < 0 || end < start || size <= end {
		return 0, 0, 0, false
	}
	return start, end, size, true
}

// parseUnsatisfiedRange parses the "bytes */size" of a 416 answer.
func parseUnsatisfiedRange(s string) (int64, bool) {
	sz, found := strings.CutPrefix(strings.TrimSpace(s), "bytes */")
	if !found {
		return 0, false
	}
	n, err := strconv.ParseInt(sz, 10, 64)
	return n, err == nil && n >= 0
}

// encoded reports whether the body is not the file's own bytes.
func encoded(resp *http.Response) bool {
	enc := resp.Header.Get("Content-Encoding")
	return (enc != "" && !strings.EqualFold(enc, "identity")) || resp.Uncompressed
}
