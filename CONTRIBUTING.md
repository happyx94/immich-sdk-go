# Contributing

Keep changes small and focused.

- **Bugs**: open an issue with your Immich server version, the call you made and what came back. Redact API keys,
  tokens and server URLs.
- **Generated code**: don't edit `immich.gen.go` or `version.gen.go` by hand. Change `oapi-codegen.yaml` or
  `internal/postgen`, run `go generate ./...` and commit the result. CI fails if the generated code doesn't match.
- **Pull requests**: one topic per PR, with a test (the tests use `net/http/httptest`). Run `go vet ./...` and
  `go test -race ./...` first.
- **Integration test**: `integration_test.go` needs a throwaway Immich server, see the comment at its top. CI runs
  it against the pinned release.

## Security

Please report security problems privately, as described in [SECURITY.md](SECURITY.md).

By contributing you agree that your contribution is licensed under the Apache License 2.0.
