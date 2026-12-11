# external

Git submodules of external repositories that are relevant to Habitat, kept here as reference material (not built or imported by Habitat code).

| Path | Source | Why |
| --- | --- | --- |
| `atgrp-spec/` | https://tangled.org/atmospheregroups.org/spec | The Atmosphere Groups (`org.atgrp`) spec, partially implemented in `internal/atgrp`. |
| `atproto-proposals/` | https://github.com/bluesky-social/proposals | AT Protocol proposals, including 0016 permissioned data (spaces), implemented in `internal/spaces`. |
| `effect/` | https://github.com/Effect-TS/effect | Effect source code, used as a reference for idiomatic Effect patterns. |
| `jetstream-spaces/` | https://github.com/bluesky-social/jetstream-spaces | Full-network archive, replay, and streaming service for atproto spaces, relevant to the firehose syncing done by `sap` and the space stream in `internal/spacestream`. |
| `atproto/` | https://github.com/bluesky-social/atproto (`main` branch) | atproto source, used as a reference for the permissioned-data work. |
| `group-host/` | https://github.com/bluesky-social/group-host | A reference group host (Rust) implementing the Atmosphere Groups spec and atproto spaces; used to cross-reference group, permission, and space behavior implemented in `internal/atgrp` and `internal/spaces`. |
| `onyx/` | https://github.com/onyx-dot-app/onyx | Onyx source, used as a reference for its connectors architecture (`backend/onyx/connectors`) when designing bridges from external systems into group spaces. Content under its `ee` directories is not MIT licensed: reference the MIT interfaces and data model only. |
| `diderot/` | https://github.com/bluesky-social/diderot | Bluesky's knowledge server (Go): ingests Slack, Notion, Linear and others into a scoped event log. Used as a reference for connector structure and source permissions when designing bridges (`internal/connector`, `internal/source`, `docs/adding-a-source.md`). |
| `airbyte/` | https://github.com/airbytehq/airbyte | Airbyte's connector monorepo, used as a reference for connector abstractions (protocol, declarative manifests, incremental cursors, rate limiting) when designing bridges (`airbyte-integrations/connectors`, `docs/platform/connector-development`). Large (about 1 GB checked out); initialize it only when needed. The repository is under the Elastic License 2.0, with individual connectors carrying their own licence in `metadata.yaml`: reference for ideas, do not copy code. |

Initialize with `git submodule update --init --recursive`.
