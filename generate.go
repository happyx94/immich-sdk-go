// Copyright 2026 happyx94
// SPDX-License-Identifier: Apache-2.0

package immich

// immich.gen.go and version.gen.go are built from spec/immich-openapi-specs.json.
// To move to another Immich release run scripts/regenerate.sh <tag>, which
// downloads that spec and then runs go generate.

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml spec/immich-openapi-specs.json
//go:generate go run ./internal/postgen -gen immich.gen.go -spec spec/immich-openapi-specs.json -tag spec/IMMICH_VERSION -version version.gen.go
