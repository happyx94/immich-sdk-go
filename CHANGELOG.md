# Changelog

## 0.1.12 (2026-12-30)

- `SyncStream` reads the sync stream (`POST /sync/stream`) line by line as an iterator of `SyncEvent` (type, raw
  data, ack), with `Decode` for the data. It stops after `SyncCompleteV1` or `SyncResetV1`. A stream that ends
  before either, including a dropped connection, gives `ErrSyncIncomplete` instead of looking like a finished sync.
  Lines are capped at 16 MiB by default (`SyncStreamOptions.MaxLineSize`); `Reset` starts the sync over. Checked
  against Immich v4.0.1.
- `SyncAcks` collects acks and keeps what Immich v4.0.1 would keep: the last ack per type, every
  `SyncPendingResetV1` ack, and only the `SyncResetV1` ack once there is one. `AckSync` sends them and clears the
  set on success.

## 0.1.11 (2026-12-28)

- `UploadMissingOptions.DryRun` hashes the files and asks the server which ones it has, but uploads nothing. Files a
  real run would send come back as `UploadMissingWouldUpload`; skipped and failed files are reported as before. Works
  for `UploadDir` too, so you can preview a folder before sending it.
- New example for `UploadDir`: a dry run, then the upload with a progress line.

## 0.1.10 (2026-12-28)

- `UploadDir` uploads the files in a folder that the server doesn't have yet, on top of `UploadMissing`.
  `FindFiles` returns the same list without uploading.
- `WalkOptions` picks the files: `Recursive`, `Include` and `Exclude` glob patterns (`*`, `?`, `[a-z]`, `[!a]`, and
  `**` for any number of folders), `IncludeHidden`, and `Extensions` or `AnyExtension`. By default it takes the image
  and video types Immich v4.0.1 accepts (`DefaultMediaExtensions`), directly in the folder, without hidden files.
  An excluded folder is not entered, symlinks are skipped, and results are sorted by relative path.
- Same rules as `uploadDirectory` in the Swift SDK.

## 0.1.9 (2026-12-28)

- Transport errors no longer show a shared link's key or slug. `http.Client` puts the full request URL in its
  errors (`Get "https://.../original?key=...": dial tcp ...`); the client now replaces the `key` and `slug` values
  with `REDACTED`. The error is still a `*url.Error` and wraps the same cause.
- `NewClient` no longer repeats a rejected base URL in its error, since it can hold a password. The errors now just
  say what is wrong.
- The `Client` field of the embedded `RawClient` is now a small wrapper around your `*http.Client` rather than the
  `*http.Client` itself. Configure the HTTP client with `WithClient` as before.

## 0.1.8 (2026-12-28)

- `ResumableDownloadOptions` has `SharedLinkKey` and `SharedLinkSlug`, so `ResumableDownload` works through a shared
  link without an API key, for the original and the playback video, and resumes with `Range` the same way. The link key
  is not written to the `.part.meta` file. A partial file from a shared-link download of the original is not resumed by
  a normal one, since the link always gets the edited version.

## 0.1.7 (2026-12-28)

- `OpenOriginal`, `OpenThumbnail` and `OpenVideoPlayback` return an `AssetMedia` with the body and its ETag,
  Content-Type, Content-Length, Last-Modified and file name (from Content-Disposition).
- They take `DownloadOptions`: `Edited` (original and thumbnail), `SharedLinkKey` or `SharedLinkSlug` to fetch through a
  shared link without an API key, `OnProgress`, and `IfNoneMatch`. When the ETag still matches, the server answers 304
  and the call returns `*NotModifiedError`.
- The existing download methods are unchanged.

## 0.1.6 (2026-12-28)

- `VideoPlayback` and `VideoPlaybackWithProgress` stream an asset's playback video (`/assets/{id}/video/playback`):
  the transcoded version if Immich made one, otherwise the original. Progress works the same as for `Download`.
- `ResumableDownload` writes the original, or the playback video with `Video: true`, to a file and picks up where an
  earlier call stopped. Data goes to `path.part` and the response's ETag to `path.part.meta`; the next call sends
  `Range` with `If-Range`. A 206 that lines up is appended, a 200 (the file changed, or the range was ignored) starts
  over, and the final size is checked before the rename. A failed download is only kept when the server sent an ETag
  or Last-Modified. Progress counts the bytes already on disk.

## 0.1.5 (2026-12-28)

- Download progress. New `DownloadWithProgress`, `ThumbnailWithProgress` and `DownloadToFileWithProgress` take a
  callback that gets `DownloadProgress` (bytes received, and the `Content-Length` or -1). Calls come as the body is
  read, at most once per 1% (and at least 256 KiB apart), plus once at the end. The existing methods are unchanged.

## 0.1.4 (2026-12-27)

- Upload progress. `UploadRequest` has `OnProgress` and `Size`, `UploadFileWithProgress` takes a callback, and
  `UploadMissingOptions` has `OnProgress`.
- Each upload reports the file bytes sent so far, counted as the streamed body is read: at most once per 1% of the
  file (and at least 256 KiB apart), plus once at the end.
- `UploadMissing` updates also carry `AllSent` and `AllQueued` for the whole call. The queued total grows as each
  batch is checked, and a failed upload's bytes are taken back out. Progress and `OnResult` calls never overlap, and
  all of them happen before the call returns.

## 0.1.3 (2026-12-27)

- `UploadMissing` hashes the next batch while the current one is checked and uploaded, so reading files and
  uploading overlap instead of taking turns. At most two batches are held at once. Results still come batch by batch:
  a file in the next batch that can't be read is reported when that batch starts, and `OnResult` calls still never
  overlap. Cancelling stops the hashing too, and no further checks are sent.

## 0.1.2 (2026-12-27)

- `UploadMissing` uploads only the files the server doesn't have yet. It hashes each file, asks
  `/assets/bulk-upload-check` in batches (`BatchSize`, default 500) and uploads the rest with `Concurrency` workers
  (default 2). It returns one `UploadMissingResult` per path, in order: uploaded, skipped with the existing asset ID,
  or failed with the error. Files with the same contents are uploaded once, and a server error fails the whole group
  instead of sending the same bytes again. `OnResult` reports each file as it finishes. If the context is cancelled,
  files it didn't get to fail with the context's error.
- `UploadFile` now checks that the file hasn't changed since it was hashed and returns `*FileChangedError` if it
  was rewritten or replaced, or if its size changes during the upload. Before, it could send a file whose contents
  didn't match the checksum it sent.
- `UploadRejectedError` for files the server turns down for a reason other than a duplicate.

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
