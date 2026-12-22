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
| 0.1.0 | v4.0.1 |

The version is also in code: `immich.ImmichVersion`.

## Usage

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	immich "github.com/happyx94/immich-sdk-go"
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
}
```

Every operation in the [Immich API docs](https://api.immich.app/) is a method on `*immich.Client`, named after its
operation id, in two forms:

- `c.GetAssetInfoWithResponse(...)` reads the body and decodes it into `JSON200`, `JSON201`, ... Non-2xx responses
  are not errors by themselves; wrap the call in `immich.CheckResponse` to get an `*immich.APIError`.
- `c.GetAssetInfo(...)` returns the `*http.Response` unread. Use this form for large binary responses.

Helpers on top of the generated code:

- `c.Upload(ctx, immich.UploadRequest{...})` streams a multipart upload from any `io.Reader`.
  `c.UploadFile(ctx, path)` also sends the file's SHA-1 so the server can skip duplicates.
- `c.Download(ctx, id)` and `c.Thumbnail(ctx, id, immich.AssetMediaSizePreview)` return the file as an
  `io.ReadCloser`.

Auth:

- API key: `immich.NewClient(url, apiKey)`, sent as `x-api-key`.
- Session token: `immich.NewClient(url, "", immich.WithAccessToken(token))`, sent as `Authorization: Bearer`. Get
  one with `LoginWithResponse`.

Credentials are only sent to the server's own scheme, host and port, so a redirect to another host doesn't carry
them. `immich.WithClient(&http.Client{...})` sets timeouts, proxies or TLS; the default client has no timeout, so set
one or use a context deadline. Requests send `User-Agent: immich-sdk-go/<version>` unless you set
`immich.WithUserAgent`.

## Generated code

`immich.gen.go` comes from [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) v2.9.0 (models and client)
and is committed so you can read it. `go generate` rebuilds it from `spec/immich-openapi-specs.json`;
`scripts/regenerate.sh <immich-tag>` downloads another release's spec first. A daily workflow does that for new
Immich releases and opens a pull request. CI fails if the committed code doesn't match `go generate`.

Choices worth knowing:

- Optional fields are pointers. Optional fields that may also be `null` are `nullable.Nullable[T]`
  ([docs](https://pkg.go.dev/github.com/oapi-codegen/nullable)), so leaving one unset doesn't send an explicit
  `null`, which Immich would treat as a filter. Use `nullable.NewNullNullable[T]()` when you do want `null`.
- Enums are string types with prefixed constants (`immich.AssetTypeEnumIMAGE`). Unknown values from a newer server
  decode fine; `Valid()` tells you if a value is one this version knows.
- Ids are `immich.UUID` (`github.com/google/uuid`).
- Integers are `int`. On 32-bit builds, byte counts over 2 GiB overflow.

## Not covered

- Realtime WebSocket events (socket.io). They aren't in the OpenAPI spec.
- The JSON-lines body of the sync stream is returned as raw bytes; parse it yourself.

## License

Apache-2.0. See [LICENSE](LICENSE). The copy of Immich's OpenAPI spec in `spec/` stays under Immich's license (see
[spec/README.md](spec/README.md)) and is not part of the Go module you download. Immich is a trademark of its
owners; this project just talks to its API.
