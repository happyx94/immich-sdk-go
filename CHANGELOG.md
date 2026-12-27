# Changelog

## 0.1.1 (2026-12-27)

- `SearchAssetPages` and `SearchSmartPages` return search results a page at a time as an `iter.Seq2`. They follow
  `nextCursor` for cursor requests (`Filter`, `OrderBy` or `Cursor` set) and `nextPage` for the older flat fields.
  `SearchSmartAll` and `CollectAssets` round them out.
- Fix: `SearchAll` stopped after the first page of a request with only flat fields, because Immich pages those
  with `nextPage` and `SearchAll` only followed `nextCursor`. It now follows both. Ranging over the same `SearchAll`
  iterator twice also starts from the first page again; before, the second range picked up at the last cursor.
- Paging stops with a `*PagingError` (`ErrRepeatedPage`, `ErrInvalidNextPage`, `ErrUnsupportedPaging`) instead of
  looping on a repeated page or sending page numbers with a cursor request, which Immich answers with a 400. The
  page that came with the bad answer is still yielded first.
- New `DownloadToFile` writes an asset's original to a temporary file and renames it into place.

## 0.1.0 (2026-12-21)

- First release, generated from Immich v4.0.1 with oapi-codegen v2.9.0.
- `NewClient` with API key or access token auth, base URL normalization and a User-Agent. Credentials and
  `WithRequestEditor` edits only go to the server's own host.
- `Upload` (with sidecar and metadata), `UploadFile`, `Download`, `Thumbnail` and `SearchAll` helpers, and
  `CheckResponse` / `APIError` for non-2xx responses.
