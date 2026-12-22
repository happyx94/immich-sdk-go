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
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// UploadRequest describes one file for [Client.Upload].
type UploadRequest struct {
	// Data is the file content. It is streamed, not buffered. Required.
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
	// Duration is the length of a video. Optional.
	Duration time.Duration
	// LivePhotoVideoID links an already uploaded video as the motion part of
	// a live photo. Optional.
	LivePhotoVideoID *openapi_types.UUID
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

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		pw.CloseWithError(writeUploadForm(mw, req))
	}()
	defer pr.Close()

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
	if req.Duration > 0 {
		fields = append(fields, [2]string{"duration", strconv.FormatInt(req.Duration.Milliseconds(), 10)})
	}
	if req.LivePhotoVideoID != nil {
		fields = append(fields, [2]string{"livePhotoVideoId", req.LivePhotoVideoID.String()})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return err
		}
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="assetData"; filename="%s"`, escapeQuotes(req.Filename)))
	h.Set("Content-Type", "application/octet-stream")
	part, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, req.Data); err != nil {
		return err
	}
	return mw.Close()
}

// UploadFile uploads the file at path. It computes the SHA-1 checksum first
// (so the server can skip duplicates) and uses the file's modification time
// for both timestamps. Use [Client.Upload] to set other fields.
func (c *Client) UploadFile(ctx context.Context, path string, reqEditors ...RequestEditorFn) (*AssetMediaResponseDto, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("immich: %s is not a regular file", path)
	}
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return c.Upload(ctx, UploadRequest{
		Data:           f,
		Filename:       filepath.Base(path),
		FileCreatedAt:  st.ModTime(),
		FileModifiedAt: st.ModTime(),
		Checksum:       hex.EncodeToString(h.Sum(nil)),
	}, reqEditors...)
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
