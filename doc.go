// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

// Package immich is a client for the Immich photo server API.
//
// Most of the package is generated from Immich's OpenAPI spec (see immich.gen.go).
// Every operation in the spec is a method on [Client], named after its operation id:
//
//	c, err := immich.NewClient("https://photos.example.com", os.Getenv("IMMICH_API_KEY"))
//	if err != nil { ... }
//	resp, err := c.GetAllAlbumsWithResponse(ctx, nil)
//	if err := immich.CheckResponse(resp, err); err != nil { ... }
//	for _, a := range *resp.JSON200 { fmt.Println(a.AlbumName) }
//
// The ...WithResponse methods read the whole body and decode it into the
// JSON200, JSON201, ... fields. The plain methods (c.DownloadAsset, c.ViewAsset)
// return the *http.Response unread, which is what you want for large files.
//
// The hand-written part is small: [NewClient] (auth, base URL, User-Agent),
// [Client.Upload] and [Client.UploadFile] for multipart uploads,
// [Client.UploadMissing] to upload only files the server doesn't have yet,
// [Client.Download] and [Client.Thumbnail] for streaming files,
// [Client.DownloadToFile] to save an original to disk,
// [Client.SearchAssetPages], [Client.SearchSmartPages] and [Client.SearchAll]
// to page through searches, [Client.SyncStream] and [Client.AckSync] for the
// sync stream, and [CheckResponse] to turn non-2xx responses into
// an [*APIError].
//
// Fields that the API allows to be null use
// [github.com/oapi-codegen/nullable.Nullable], so "not set" and "null" are
// different:
//
//	filter := immich.MetadataSearchDto{City: nullable.NewNullableWithValue("Paris")}
//	if w, err := asset.Width.Get(); err == nil { ... } // err if null or missing
//	asset.Width.IsNull(); asset.Width.IsSpecified()
//
// An optional nullable field left at its zero value is not sent. A required
// nullable field in a request body is always sent, so its zero value sends
// null.
//
// The code targets the Immich release in [ImmichVersion].
package immich
