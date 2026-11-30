# external

Git submodules of external repositories that are relevant to Habitat, kept here as reference material (not built or imported by Habitat code).

| Path | Source | Why |
| --- | --- | --- |
| `opensocial-proposal/` | https://tangled.org/atmospheregroups.org/spec | The opensocial group proposal, partially implemented in `internal/opensocial`. |
| `atproto-proposals/` | https://github.com/bluesky-social/proposals | AT Protocol proposals, including 0016 permissioned data (spaces), implemented in `internal/spaces`. |
| `effect/` | https://github.com/Effect-TS/effect | Effect source code, used as a reference for idiomatic Effect patterns. |
| `jetstream/` | https://github.com/bluesky-social/jetstream | Full-network archive, replay, and streaming service for atproto, relevant to the firehose syncing done by `sap`. |
| `atproto/` | https://github.com/bluesky-social/atproto (`permissioned-data` branch) | atproto source, used as a reference for the permissioned-data work. |
| `group-host/` | https://github.com/bluesky-social/group-host | A reference group host (Rust) implementing the Atmosphere Groups spec and atproto spaces; used to cross-reference group, permission, and space behavior implemented in `internal/opensocial` and `internal/spaces`. |

Initialize with `git submodule update --init --recursive`.
