# Changelog

## 0.1.0 (2026-12-21)

- First release, generated from Immich v4.0.1 with oapi-codegen v2.9.0.
- `NewClient` with API key or access token auth, base URL normalization and a User-Agent. Credentials and
  `WithRequestEditor` edits only go to the server's own host.
- `Upload` (with sidecar and metadata), `UploadFile`, `Download`, `Thumbnail` and `SearchAll` helpers, and
  `CheckResponse` / `APIError` for non-2xx responses.
