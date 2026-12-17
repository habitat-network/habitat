# external

Git submodules of external repositories that are relevant to Habitat, kept here as reference material (not built or imported by Habitat code).

| Path | Source | Why |
| --- | --- | --- |
| `atgrp-spec/` | https://tangled.org/atmospheregroups.org/spec | The Atmosphere Groups (`org.atgrp`) spec, partially implemented in `internal/atgrp`. |
| `atproto-proposals/` | https://github.com/bluesky-social/proposals | AT Protocol proposals, including 0016 permissioned data (spaces), implemented in `internal/spaces`. |
| `effect/` | https://github.com/Effect-TS/effect | Effect source code, used as a reference for idiomatic Effect patterns. |
| `jetstream-spaces/` | https://github.com/bluesky-social/jetstream-spaces | Full-network archive, replay, and streaming service for atproto spaces, relevant to the firehose syncing done by `sap` and the space stream in `internal/spacestream`. |
| `atproto/` | https://github.com/bluesky-social/atproto (`main` branch) | atproto source, used as a reference for the permissioned-data work. |
| `laravel-go/` | https://github.com/laravel/go-framework | Laravel for Go (`go.laravel.com`), pear imports a few of its packages (`web`, `routing`, `middleware`, `session`, `inertia`, `config`, `vite`) to serve its browser sign-in pages, without a full Laravel app. Its `docs/` mirror https://laravel.com/go/docs. |
| `group-host/` | https://github.com/bluesky-social/group-host | A reference group host (Rust) implementing the Atmosphere Groups spec and atproto spaces; used to cross-reference group, permission, and space behavior implemented in `internal/atgrp` and `internal/spaces`. |
| `nango/` | https://github.com/nangohq/nango | Nango source, used as a reference for third-party credential storage, token refresh, and controlled credential access (connect sessions, proxy) when designing pear's credential store. |

Initialize with `git submodule update --init --recursive`.
