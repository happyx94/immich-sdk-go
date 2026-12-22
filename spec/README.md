# spec

`immich-openapi-specs.json` is an unmodified copy of Immich's OpenAPI description from
[immich-app/immich](https://github.com/immich-app/immich/tree/main/open-api) at the tag in `IMMICH_VERSION`. It
belongs to the Immich project and is distributed under Immich's license (AGPL-3.0). It is kept here so `go generate`
is reproducible and changes between Immich releases show up in diffs.

The `go.mod` in this directory keeps it out of the published Go module: `go get` does not download it and it is not
part of the library.

`scripts/regenerate.sh <tag>` refreshes both files and the generated code.
