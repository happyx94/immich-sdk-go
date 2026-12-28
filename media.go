// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// DownloadOptions configures [Client.OpenOriginal], [Client.OpenThumbnail]
// and [Client.OpenVideoPlayback]. The zero value fetches the same file as
// [Client.Download], [Client.Thumbnail] and [Client.VideoPlayback].
type DownloadOptions struct {
	// Edited asks for the edited version, if the asset has edits. Nil leaves
	// it to the server, which serves the unedited file. OpenVideoPlayback
	// ignores it: Immich has no edited playback video.
	Edited *bool

	// SharedLinkKey makes the request as a shared link, using the link's key
	// (the last part of its /share/ URL). The server then lets you see only
	// the assets in that link, always serves the edited version, and, for
	// OpenOriginal, needs a link that allows downloads. Anything outside
	// that gets a 404. The client's own credentials are still sent but not
	// used.
	SharedLinkKey string
	// SharedLinkSlug is the same for a link with a custom slug. If both are
	// set, the server uses the key.
	SharedLinkSlug string

	// IfNoneMatch is an ETag from an earlier [AssetMedia]. If the file is
	// unchanged, the server answers 304 and the call returns a
	// [*NotModifiedError] instead of a body.
	IfNoneMatch string

	// OnProgress, if set, is called as the body is read, as described for
	// [Client.DownloadWithProgress].
	OnProgress func(DownloadProgress)
}

// AssetMedia is an open file from the server. The caller must close Body.
type AssetMedia struct {
	Body io.ReadCloser
	// ContentType is the Content-Type header, such as "image/webp".
	ContentType string
	// ContentLength is the body size, or -1 if the server didn't send one.
	ContentLength int64
	// ETag identifies this version of the file. Pass it as
	// [DownloadOptions.IfNoneMatch] to skip the download next time if it
	// hasn't changed. Empty if the server sent none.
	ETag string
	// LastModified is the file's modification time, or zero if not sent.
	LastModified time.Time
	// FileName is the name from Content-Disposition, or "" if there is none.
	// Immich sends the asset's file name (its storage template name if the
	// template is on), and for a thumbnail that name with the size added.
	// Through a shared link that hides metadata, thumbnails are named after
	// the asset ID instead.
	FileName string
}

// NotModifiedError is returned when [DownloadOptions.IfNoneMatch] matched
// and the server answered 304 Not Modified.
type NotModifiedError struct {
	// ETag is the ETag the server sent with the 304, usually the same one.
	ETag string
}

func (e *NotModifiedError) Error() string {
	return "immich: 304: not modified"
}

// OpenOriginal opens an asset's original file (GET /assets/{id}/original),
// with the options in opts, which may be nil.
func (c *Client) OpenOriginal(ctx context.Context, id openapi_types.UUID, opts *DownloadOptions, reqEditors ...RequestEditorFn) (*AssetMedia, error) {
	o := derefDownloadOptions(opts)
	params := &DownloadAssetParams{Edited: o.Edited, Key: nonEmpty(o.SharedLinkKey), Slug: nonEmpty(o.SharedLinkSlug)}
	resp, err := c.DownloadAsset(ctx, id, params, o.editors(reqEditors)...)
	return openMedia(resp, err, o.OnProgress)
}

// OpenThumbnail opens a resized image of an asset (GET
// /assets/{id}/thumbnail), as described for [Client.Thumbnail], with the
// options in opts, which may be nil. An empty size means the server's
// default, [AssetMediaSizeThumbnail].
//
// For [AssetMediaSizeFullsize] Immich may redirect: to the original file
// when it's a web-friendly image and the edited version wasn't asked for
// (through a shared link it always is), or to the preview when there is no
// full-size image. The redirect is followed, and the result describes the
// file that was finally served. The original needs download permission.
func (c *Client) OpenThumbnail(ctx context.Context, id openapi_types.UUID, size AssetMediaSize, opts *DownloadOptions, reqEditors ...RequestEditorFn) (*AssetMedia, error) {
	o := derefDownloadOptions(opts)
	params := &ViewAssetParams{Edited: o.Edited, Key: nonEmpty(o.SharedLinkKey), Slug: nonEmpty(o.SharedLinkSlug)}
	if size != "" {
		params.Size = &size
	}
	resp, err := c.ViewAsset(ctx, id, params, o.editors(reqEditors)...)
	return openMedia(resp, err, o.OnProgress)
}

// OpenVideoPlayback opens an asset's playback video (GET
// /assets/{id}/video/playback), as described for [Client.VideoPlayback],
// with the options in opts, which may be nil. Edited is ignored.
func (c *Client) OpenVideoPlayback(ctx context.Context, id openapi_types.UUID, opts *DownloadOptions, reqEditors ...RequestEditorFn) (*AssetMedia, error) {
	o := derefDownloadOptions(opts)
	params := &PlayAssetVideoParams{Key: nonEmpty(o.SharedLinkKey), Slug: nonEmpty(o.SharedLinkSlug)}
	resp, err := c.PlayAssetVideo(ctx, id, params, o.editors(reqEditors)...)
	return openMedia(resp, err, o.OnProgress)
}

func derefDownloadOptions(opts *DownloadOptions) DownloadOptions {
	if opts == nil {
		return DownloadOptions{}
	}
	return *opts
}

// editors puts the If-None-Match header first, so the caller's editors can
// still change it.
func (o DownloadOptions) editors(reqEditors []RequestEditorFn) []RequestEditorFn {
	if o.IfNoneMatch == "" {
		return reqEditors
	}
	etag := o.IfNoneMatch
	return append([]RequestEditorFn{func(_ context.Context, req *http.Request) error {
		req.Header.Set("If-None-Match", etag)
		return nil
	}}, reqEditors...)
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func openMedia(resp *http.Response, err error, onProgress func(DownloadProgress)) (*AssetMedia, error) {
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotModified {
		resp.Body.Close()
		return nil, &NotModifiedError{ETag: resp.Header.Get("ETag")}
	}
	body, err := streamBodyProgress(resp, nil, onProgress)
	if err != nil {
		return nil, err
	}
	m := &AssetMedia{
		Body:          body,
		ContentType:   resp.Header.Get("Content-Type"),
		ContentLength: resp.ContentLength,
		ETag:          resp.Header.Get("ETag"),
		FileName:      dispositionFileName(resp.Header.Get("Content-Disposition")),
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		m.LastModified = t
	}
	return m, nil
}

// dispositionFileName returns the file name in a Content-Disposition value:
// the RFC 5987 filename*=UTF-8'lang'... form Immich uses, else a plain
// filename=. Only the last path part is kept, and "", "." and ".." give "".
// It parses by hand because Immich percent-encodes with encodeURIComponent,
// which leaves characters such as ( and ) that mime.ParseMediaType rejects.
func dispositionFileName(v string) string {
	var plain, extended string
	parts := strings.Split(v, ";")
	for _, part := range parts[1:] {
		name, raw, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		raw = strings.TrimSpace(raw)
		switch name {
		case "filename*":
			charset, rest, ok := strings.Cut(raw, "'")
			if !ok || !strings.EqualFold(charset, "utf-8") {
				continue
			}
			if _, rest, ok = strings.Cut(rest, "'"); !ok {
				continue
			}
			if dec, err := url.PathUnescape(rest); err == nil {
				extended = dec
			}
		case "filename":
			if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
				raw = strings.ReplaceAll(raw[1:len(raw)-1], `\"`, `"`)
			}
			plain = raw
		}
	}
	name := extended
	if name == "" {
		name = plain
	}
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "." || name == ".." {
		return ""
	}
	return name
}
