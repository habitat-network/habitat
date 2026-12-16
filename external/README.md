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
| `laravel-go/` | https://github.com/laravel/go | The Laravel for Go application skeleton (`bootstrap/`, `services/`, `handlers/`, `routes/`), used as a reference for how `cmd/pear` and its handlers are laid out. |
| `laravel-go-framework/` | https://github.com/laravel/go-framework | The Laravel for Go framework itself, with its docs in `docs/` (`services.md`, `handlers.md`, `responses.md`); reference for the request/response handler type and the `Services` struct. |

Initialize with `git submodule update --init --recursive`.
