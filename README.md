# immich-sdk-go

[![Go Reference](https://pkg.go.dev/badge/github.com/happyx94/immich-sdk-go.svg)](https://pkg.go.dev/github.com/happyx94/immich-sdk-go)
[![CI](https://github.com/happyx94/immich-sdk-go/actions/workflows/ci.yml/badge.svg)](https://github.com/happyx94/immich-sdk-go/actions/workflows/ci.yml)

Unofficial Go client for the [Immich](https://immich.app) API, generated from Immich's OpenAPI spec and regenerated
when Immich releases.

immich-sdk-go by Lu Labs, maintained by [@happyx94](https://github.com/happyx94). Not affiliated with or endorsed by
the Immich project or FUTO.

Go tools that talk to Immich usually hand-write the few endpoints they need. This is the whole API, typed, plus a
small layer for auth, uploads and downloads.

This is an API client library. If you want a command-line tool to upload or migrate photos, see
[simulot/immich-go](https://github.com/simulot/immich-go), which is a different project.

## Install

```sh
go get github.com/happyx94/immich-sdk-go
```

Needs Go 1.26 or newer. Dependencies: `github.com/oapi-codegen/runtime` and `github.com/oapi-codegen/nullable`.

## Versions

Each release is generated from one Immich release. Use the one that matches your server; nearby server versions
usually work since Immich rarely removes fields.

| immich-sdk-go | Immich API |
| --- | --- |
| 0.1.0 to 0.1.7 | v4.0.1 |

The version is also in code: `immich.ImmichVersion`.

Versioning while on v0: regenerating for a new Immich release bumps the minor version (0.1.0 to 0.2.0), fixes to the
hand-written code bump the patch version.

## Usage

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	immich "github.com/happyx94/immich-sdk-go"
	"github.com/oapi-codegen/nullable"
)

func main() {
	ctx := context.Background()
	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}

	albums, err := c.GetAllAlbumsWithResponse(ctx, nil)
	if err := immich.CheckResponse(albums, err); err != nil {
		log.Fatal(err)
	}
	for _, a := range *albums.JSON200 {
		fmt.Println(a.AlbumName, a.AssetCount)
	}

	up, err := c.UploadFile(ctx, "IMG_0001.jpg")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("uploaded", up.Id, up.Status) // "created" or "duplicate"

	query := "dog on the beach"
	found, err := c.SearchSmartWithResponse(ctx, immich.SmartSearchDto{Query: &query})
	if err := immich.CheckResponse(found, err); err != nil {
		log.Fatal(err)
	}
	for _, asset := range found.JSON200.Assets.Items {
		fmt.Println(asset.Id, asset.OriginalFileName)
	}

	fav := true
	favs, err := c.SearchAssetsWithResponse(ctx, nil, immich.MetadataSearchDto{IsFavorite: &fav})
	if err := immich.CheckResponse(favs, err); err != nil {
		log.Fatal(err)
	}
	fmt.Println(favs.JSON200.Assets.Count, "favorites")

	// Every match, one page at a time.
	size := 500
	for page, err := range c.SearchAssetPages(ctx, immich.MetadataSearchDto{IsFavorite: &fav, Size: &size}) {
		if err != nil {
			log.Fatal(err)
		}
		for _, asset := range page {
			fmt.Println(asset.OriginalFileName)
		}
	}

	// Nullable fields: set a filter, read a value.
	beach, err := c.SearchAssetsWithResponse(ctx, nil, immich.MetadataSearchDto{
		City: nullable.NewNullableWithValue("Cannon Beach"),
	})
	if err := immich.CheckResponse(beach, err); err != nil {
		log.Fatal(err)
	}
	for _, asset := range beach.JSON200.Assets.Items {
		if w, err := asset.Width.Get(); err == nil {
			fmt.Println(asset.OriginalFileName, w, "px wide")
		}
	}
}
```

Every operation in the [Immich API docs](https://api.immich.app/) is a method on `*immich.Client`, named after its
operation id, in two forms:

- `c.GetAssetInfoWithResponse(...)` reads the body and decodes it into `JSON200`, `JSON201`, ... Non-2xx responses
  are not errors by themselves; wrap the call in `immich.CheckResponse` to get an `*immich.APIError`.
- `c.GetAssetInfo(...)` returns the `*http.Response` unread. Use this form for large binary responses.

Helpers on top of the generated code:

- `c.Upload(ctx, immich.UploadRequest{...})` streams a multipart upload from any `io.Reader`, with an optional XMP
  sidecar and metadata items. `c.UploadFile(ctx, path)` also sends the file's SHA-1 so the server can skip
  duplicates.
- `c.UploadMissing(ctx, paths, nil)` uploads only the files the server doesn't have. It hashes them, asks
  `/assets/bulk-upload-check` in batches (500 by default) and uploads the rest a few at a time (2 by default). The
  next batch is hashed while the current one uploads. Each
  path gets a result with status `UploadMissingUploaded`, `UploadMissingSkipped` (with the existing asset ID) or
  `UploadMissingFailed` (with the error). A file that changes after it was hashed fails with `*FileChangedError`.
- `c.UploadDir(ctx, dir, &immich.WalkOptions{Recursive: true}, nil)` does the same for a folder. By default it picks
  the image and video types Immich accepts, directly in the folder, and skips hidden files. `Include` and `Exclude`
  take glob patterns (`*.jpg`, `2024/**`, `IMG_*.jpg`); a pattern without a `/` matches names at any depth, and an
  excluded folder is not entered. Symlinks are skipped. `immich.FindFiles` returns the list without uploading.
- Set `DryRun` on `UploadMissingOptions` to see what `UploadMissing` or `UploadDir` would send: files are hashed and
  checked, nothing is uploaded, and the ones a real run would send get status `UploadMissingWouldUpload`.
- Upload progress: set `OnProgress` on `UploadRequest` or `UploadMissingOptions`, or call
  `c.UploadFileWithProgress(ctx, path, fn)`. It reports bytes sent per file, at most once per 1% of the file (and at
  least 256 KiB apart) plus once at the end. `UploadMissing` also gives running totals for the whole call.

  ```go
  res, err := c.UploadMissing(ctx, paths, &immich.UploadMissingOptions{
  	OnProgress: func(p immich.UploadMissingProgress) {
  		fmt.Printf("%s %d/%d, all %d/%d\n", p.Path, p.Sent, p.Total, p.AllSent, p.AllQueued)
  	},
  })
  ```

- `c.SearchAssetPages(ctx, filter)` and `c.SearchSmartPages(ctx, query)` return search results one page at a time
  as an iterator, fetching the next page as you loop. They follow both ways Immich pages: `nextCursor` for requests
  with `Filter`, `OrderBy` or `Cursor` set, and page numbers for the older flat fields. `c.SearchAll` and
  `c.SearchSmartAll` yield one asset at a time, and `immich.CollectAssets(pages)` gathers every page into a slice.
  A server that repeats a page, or answers a cursor request with page numbers, ends the loop with a
  `*immich.PagingError` (check it with `errors.Is(err, immich.ErrRepeatedPage)` and friends). Smart search with
  `Filter` set only pages on Immich v4; v3.2 to v3.x return the first page with no next token, so use the flat
  fields there.
- `c.Download(ctx, id)` and `c.Thumbnail(ctx, id, immich.AssetMediaSizePreview)` return the file as an
  `io.ReadCloser`. `c.DownloadToFile(ctx, id, path)` writes the original to a temporary file next to `path` and
  renames it into place when complete, so a failed download leaves `path` untouched. A symlink at `path` is
  replaced, not followed.
- Download progress: `c.DownloadWithProgress`, `c.ThumbnailWithProgress` and `c.DownloadToFileWithProgress` take a
  `func(immich.DownloadProgress)`. It's called as the body is read, on the reading goroutine, with the bytes received
  and the `Content-Length` (`Total` is -1 when the server didn't send one or the transport unpacked gzip): at most
  once per 1% (and at least 256 KiB apart), plus once at the end. A body that's cut short gets no final call (when its length is known or it's chunked).
- `c.VideoPlayback(ctx, id)` and `c.VideoPlaybackWithProgress` stream a video's playback version (transcoded if
  Immich made one, else the original). A photo gives a 404 `*immich.APIError`.
- `c.ResumableDownload(ctx, id, path, opts)` downloads the original (or the playback video with
  `&immich.ResumableDownloadOptions{Video: true}`) and resumes after a failure or cancel. Partial data stays in
  `path.part`, with the ETag in `path.part.meta`, and the next call asks for the rest with `Range` and `If-Range`. If
  the file changed on the server it starts over, and the final size is checked before `path` is replaced. Set
  `SharedLinkKey` or `SharedLinkSlug` to download through a shared link instead of with an API key. Call it again
  with the same path to continue:

  ```go
  for {
      _, err := c.ResumableDownload(ctx, id, "clip.mp4", &immich.ResumableDownloadOptions{Video: true})
      var apiErr *immich.APIError
      if err == nil || ctx.Err() != nil || errors.As(err, &apiErr) {
          break
      }
      time.Sleep(5 * time.Second)
  }
  ```

- `c.OpenOriginal`, `c.OpenThumbnail` and `c.OpenVideoPlayback` take `*immich.DownloadOptions` and return an
  `*immich.AssetMedia`: the body plus its ETag, Content-Type, length, Last-Modified and file name. Options cover the
  edited version, a shared link (`SharedLinkKey` or `SharedLinkSlug`, so no API key is needed), progress, and
  `IfNoneMatch` for caching: if the file is unchanged you get an `*immich.NotModifiedError` instead of a body.

  ```go
  m, err := c.OpenThumbnail(ctx, id, immich.AssetMediaSizePreview, &immich.DownloadOptions{IfNoneMatch: cachedETag})
  var nm *immich.NotModifiedError
  switch {
  case errors.As(err, &nm):
      // use the cached copy
  case err != nil:
      return err
  default:
      defer m.Body.Close()
      // read m.Body, keep m.ETag
  }
  ```

- `c.SyncStream(ctx, types, opts)` reads the sync stream Immich's mobile app uses (`POST /sync/stream`, JSON lines)
  as an iterator of `immich.SyncEvent` values: `Type`, raw `Data` and `Ack`. The data shapes aren't in the OpenAPI
  spec, so decode `Data` into your own struct with `ev.Decode(&v)`. A full stream ends with `SyncCompleteV1`; a body
  that ends without it gives `immich.ErrSyncIncomplete`, so you know to open it again. On `SyncResetV1`, clear what
  you stored, ack it and start over. Add the ack of every event, including `SyncAckV1` lines, to an
  `immich.SyncAcks`. It keeps what the server would keep, the last ack per type, so a request stays well under the
  server's limit of 1000, and `c.AckSync` sends them. Sync needs a session token (`WithAccessToken`); an API key
  gets a 403.

  ```go
  var acks immich.SyncAcks
  for ev, err := range c.SyncStream(ctx, []immich.SyncRequestType{immich.SyncRequestTypeAssetsV2}, nil) {
      if err != nil {
          _ = c.AckSync(context.WithoutCancel(ctx), &acks) // what was stored before the error still counts
          return err
      }
      switch ev.Type {
      case immich.SyncEntityTypeAssetV2:
          var a struct {
              ID               immich.UUID `json:"id"`
              OriginalFileName string      `json:"originalFileName"`
          }
          if err := ev.Decode(&a); err != nil {
              return err
          }
          // store a
      case immich.SyncEntityTypeAssetDeleteV1:
          // remove it
      }
      acks.Add(ev.Ack)
  }
  return c.AckSync(ctx, &acks)
  ```

Auth:

- API key: `immich.NewClient(url, apiKey)`, sent as `x-api-key`.
- Session token: `immich.NewClient(url, "", immich.WithAccessToken(token))`, sent as `Authorization: Bearer`. Get
  one with `LoginWithResponse`.

Credentials and `immich.WithRequestEditor` edits are only applied to requests for the server's own host and port, so
a redirect to another host doesn't carry them. A redirect from http to https on the same host keeps them. `immich.WithClient(&http.Client{...})` sets timeouts, proxies or TLS; the default client has no timeout, so set
one or use a context deadline. Requests send `User-Agent: immich-sdk-go/<version>` unless you set
`immich.WithUserAgent`.

## Generated code

`immich.gen.go` comes from [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) v2.9.0 (models and client)
and is committed so you can read it. `go generate` rebuilds it from `spec/immich-openapi-specs.json`;
`scripts/regenerate.sh <immich-tag>` downloads another release's spec first. A daily workflow does that for new
Immich releases and opens a pull request. CI fails if the committed code doesn't match `go generate`.

Choices worth knowing:

- Optional fields are pointers. Fields that may be `null` are `nullable.Nullable[T]`
  ([docs](https://pkg.go.dev/github.com/oapi-codegen/nullable)):
  - Optional ones are left out when unset, so they don't send an explicit `null`, which Immich would treat as a
    filter. Set one with `nullable.NewNullableWithValue(v)`, or `nullable.NewNullNullable[T]()` when you do want
    `null`.
  - Required ones (in a few request bodies) are always sent; left at the zero value they send `null`.
  - Reading: `v, err := f.Get()` returns an error when the value is null or missing; `f.IsNull()` and
    `f.IsSpecified()` tell the two apart.
- Enums are string types with prefixed constants (`immich.AssetTypeEnumIMAGE`). Unknown values from a newer server
  decode fine; `Valid()` tells you if a value is one this version knows.
- Ids are `immich.UUID` (`github.com/google/uuid`).
- Integers are `int`. On 32-bit builds, byte counts over 2 GiB overflow.

## Not covered

- Realtime WebSocket events (socket.io). They aren't in the OpenAPI spec.
- Typed structs for the sync stream data. Immich doesn't publish them in the spec, so `SyncEvent.Data` is raw JSON.

## License

Apache-2.0. See [LICENSE](LICENSE). The copy of Immich's OpenAPI spec in `spec/` stays under Immich's license (see
[spec/README.md](spec/README.md)) and is not part of the Go module you download. `immich.gen.go` is generated from
that spec and includes its type names and field descriptions. Immich is a trademark of its
owners; this project just talks to its API.
