// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// UploadRequest describes one file for [Client.Upload].
type UploadRequest struct {
	// Data is the file content. It is streamed, not buffered. Required.
	//
	// Upload stops reading Data before it returns. If the request fails while
	// a Read is in progress, Upload waits for that Read to return, so a
	// reader that can block forever (a network stream, a pipe) should have
	// its own timeout or be closed by the caller on cancellation.
	Data io.Reader
	// Filename is the original file name, such as "IMG_0001.jpg". Immich uses
	// its extension to detect the file type. Required.
	Filename string
	// FileCreatedAt and FileModifiedAt are the file's timestamps. Immich
	// prefers the date in the file's EXIF data when there is one. Zero means
	// now.
	FileCreatedAt  time.Time
	FileModifiedAt time.Time
	// Checksum is the SHA-1 of Data, hex encoded. When set, it is sent as
	// x-immich-checksum and the server can answer "duplicate" without
	// storing the file again. Optional.
	Checksum string
	// IsFavorite marks the asset as a favorite.
	IsFavorite bool
	// Visibility sets the asset's visibility (timeline, archive, hidden,
	// locked). Empty leaves the server default.
	Visibility AssetVisibility
	// Duration is the length of a video, sent in whole milliseconds (less
	// than 1ms is not sent). Optional.
	Duration time.Duration
	// LivePhotoVideoID links an already uploaded video as the motion part of
	// a live photo. Optional.
	LivePhotoVideoID *openapi_types.UUID
	// Sidecar is an XMP sidecar file for the asset, sent as sidecarData.
	// Optional; same reading rules as Data.
	Sidecar io.Reader
	// Metadata is a list of asset metadata items, sent as JSON. Optional.
	Metadata []AssetMetadataUpsertItemDto
	// Size is the length of Data in bytes. It is only used for progress, as
	// UploadProgress.Total; zero or less means unknown (Total is then -1).
	// Optional.
	Size int64
	// OnProgress, if set, is called as Data is sent, for progress reporting:
	// at most once per 1% of Size (and at least 256 KiB apart), plus once when
	// Data has been read to the end. It counts the bytes of Data handed to
	// the request, which runs a little ahead of the network (by about the
	// size of the OS send buffers); the sidecar and the form fields are not counted. Calls never
	// overlap, and all of them happen before Upload returns. Optional.
	OnProgress func(UploadProgress)
}

// Upload uploads one file as a new asset.
//
// If the server already has the same file it answers with status
// [AssetMediaStatusDuplicate] and the existing asset's id; that is not an
// error. A non-2xx response returns an [*APIError].
func (c *Client) Upload(ctx context.Context, req UploadRequest, reqEditors ...RequestEditorFn) (*AssetMediaResponseDto, error) {
	if req.Data == nil {
		return nil, errors.New("immich: UploadRequest.Data is nil")
	}
	if req.Filename == "" {
		return nil, errors.New("immich: UploadRequest.Filename is empty")
	}
	now := time.Now()
	if req.FileCreatedAt.IsZero() {
		req.FileCreatedAt = now
	}
	if req.FileModifiedAt.IsZero() {
		req.FileModifiedAt = now
	}
	if req.OnProgress != nil {
		total := req.Size
		if total <= 0 {
			total = -1
		}
		req.Data = newProgressReader(req.Data, total, req.OnProgress)
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(writeUploadForm(mw, req))
	}()
	// Make the writer stop and wait for it, so nothing reads req.Data or
	// req.Sidecar after Upload returns.
	defer func() {
		pr.CloseWithError(errUploadDone)
		<-done
	}()

	var params *UploadAssetParams
	if req.Checksum != "" {
		params = &UploadAssetParams{XImmichChecksum: &req.Checksum}
	}
	resp, err := c.UploadAssetWithBody(ctx, params, mw.FormDataContentType(), pr, reqEditors...)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, newAPIError(resp.StatusCode, body)
	}
	var out AssetMediaResponseDto
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("immich: decoding upload response: %w", err)
	}
	return &out, nil
}

var errUploadDone = errors.New("immich: upload finished")

func writeUploadForm(mw *multipart.Writer, req UploadRequest) error {
	fields := [][2]string{
		{"fileCreatedAt", formatTime(req.FileCreatedAt)},
		{"fileModifiedAt", formatTime(req.FileModifiedAt)},
	}
	if req.IsFavorite {
		fields = append(fields, [2]string{"isFavorite", "true"})
	}
	if req.Visibility != "" {
		fields = append(fields, [2]string{"visibility", string(req.Visibility)})
	}
	if req.Duration >= time.Millisecond {
		fields = append(fields, [2]string{"duration", strconv.FormatInt(req.Duration.Milliseconds(), 10)})
	}
	if req.LivePhotoVideoID != nil {
		fields = append(fields, [2]string{"livePhotoVideoId", req.LivePhotoVideoID.String()})
	}
	if len(req.Metadata) > 0 {
		b, err := json.Marshal(req.Metadata)
		if err != nil {
			return fmt.Errorf("immich: encoding upload metadata: %w", err)
		}
		fields = append(fields, [2]string{"metadata", string(b)})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return err
		}
	}
	if err := writeFilePart(mw, "assetData", req.Filename, req.Data); err != nil {
		return err
	}
	if req.Sidecar != nil {
		if err := writeFilePart(mw, "sidecarData", req.Filename+".xmp", req.Sidecar); err != nil {
			return err
		}
	}
	return mw.Close()
}

func writeFilePart(mw *multipart.Writer, field, filename string, r io.Reader) error {
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, escapeQuotes(filename)))
	h.Set("Content-Type", "application/octet-stream")
	part, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, r)
	return err
}

// UploadFile uploads the file at path. It computes the SHA-1 checksum first
// (so the server can skip duplicates) and uses the file's modification time
// for both timestamps. Use [Client.Upload] to set other fields, and
// [Client.UploadMissing] to skip sending files the server already has.
//
// If the file changes after it was hashed (size, modification time or
// identity) or while it is sent, UploadFile returns a [*FileChangedError]
// instead of sending content that doesn't match the checksum.
func (c *Client) UploadFile(ctx context.Context, path string, reqEditors ...RequestEditorFn) (*AssetMediaResponseDto, error) {
	sum, info, err := hashFile(ctx, path)
	if err != nil {
		return nil, err
	}
	return c.uploadHashed(ctx, hashedFile{path: path, checksum: sum, info: info}, nil, reqEditors)
}

// UploadFileWithProgress is [Client.UploadFile] with a progress callback.
// onProgress is called as the file is sent, the same way as
// [UploadRequest.OnProgress], with Total set to the file size. Hashing the
// file first is not reported.
func (c *Client) UploadFileWithProgress(ctx context.Context, path string, onProgress func(UploadProgress), reqEditors ...RequestEditorFn) (*AssetMediaResponseDto, error) {
	sum, info, err := hashFile(ctx, path)
	if err != nil {
		return nil, err
	}
	return c.uploadHashed(ctx, hashedFile{path: path, checksum: sum, info: info}, onProgress, reqEditors)
}

// Download returns the original file of an asset. The caller must close the
// returned body.
func (c *Client) Download(ctx context.Context, id openapi_types.UUID, reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	return streamBody(c.DownloadAsset(ctx, id, nil, reqEditors...))
}

// Thumbnail returns a resized image of an asset: [AssetMediaSizeThumbnail]
// (small, webp by default), [AssetMediaSizePreview] (large, jpeg by default)
// or [AssetMediaSizeFullsize]. The caller must close the returned body.
func (c *Client) Thumbnail(ctx context.Context, id openapi_types.UUID, size AssetMediaSize, reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	var params *ViewAssetParams
	if size != "" {
		params = &ViewAssetParams{Size: &size}
	}
	return streamBody(c.ViewAsset(ctx, id, params, reqEditors...))
}

// DownloadWithProgress is [Client.Download] with a progress callback.
//
// onProgress is called as the returned body is read, on the goroutine reading
// it: at most once per 1% of the Content-Length (and at least 256 KiB apart),
// plus once when the body has been read to the end. If the server sent no
// Content-Length, Total is -1 and calls come every 256 KiB. A body that is cut
// short gets no final call when its length is known or it is chunked. Received
// only goes up.
func (c *Client) DownloadWithProgress(ctx context.Context, id openapi_types.UUID, onProgress func(DownloadProgress), reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	resp, err := c.DownloadAsset(ctx, id, nil, reqEditors...)
	return streamBodyProgress(resp, err, onProgress)
}

// ThumbnailWithProgress is [Client.Thumbnail] with a progress callback, called
// as described for [Client.DownloadWithProgress].
func (c *Client) ThumbnailWithProgress(ctx context.Context, id openapi_types.UUID, size AssetMediaSize, onProgress func(DownloadProgress), reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	var params *ViewAssetParams
	if size != "" {
		params = &ViewAssetParams{Size: &size}
	}
	resp, err := c.ViewAsset(ctx, id, params, reqEditors...)
	return streamBodyProgress(resp, err, onProgress)
}

// VideoPlayback returns an asset's playback video: the version Immich
// transcoded for playback if it made one, otherwise the original file. It
// fails with a 404 [*APIError] for an asset that isn't a video. The caller
// must close the returned body. Use [Client.ResumableDownload] with Video set
// to write it to a file.
func (c *Client) VideoPlayback(ctx context.Context, id openapi_types.UUID, reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	return streamBody(c.PlayAssetVideo(ctx, id, nil, reqEditors...))
}

// VideoPlaybackWithProgress is [Client.VideoPlayback] with a progress
// callback, called as described for [Client.DownloadWithProgress].
func (c *Client) VideoPlaybackWithProgress(ctx context.Context, id openapi_types.UUID, onProgress func(DownloadProgress), reqEditors ...RequestEditorFn) (io.ReadCloser, error) {
	resp, err := c.PlayAssetVideo(ctx, id, nil, reqEditors...)
	return streamBodyProgress(resp, err, onProgress)
}

// streamBodyProgress is streamBody with the body wrapped to report progress
// to fn, if fn is set.
func streamBodyProgress(resp *http.Response, err error, fn func(DownloadProgress)) (io.ReadCloser, error) {
	body, err := streamBody(resp, err)
	if err != nil || fn == nil {
		return body, err
	}
	return newProgressBody(body, resp.ContentLength, fn), nil
}

func streamBody(resp *http.Response, err error) (io.ReadCloser, error) {
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return nil, newAPIError(resp.StatusCode, body)
	}
	return resp.Body, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "", "\n", "")

func escapeQuotes(s string) string { return quoteEscaper.Replace(s) }
