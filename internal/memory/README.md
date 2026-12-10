# internal/memory

Saves *memories*: short notes a member asks an assistant to remember for their
org. Used by the `create_memory` MCP tool (`internal/mcpserver`) and the share
page endpoints (`internal/memory/sharehttp`). Rationale and decisions:
[the design spec](../../docs/superpowers/specs/2026-12-10-mcp-memories-design.md).

## Who can read a memory

**The org owns every memory space, so an org credential can read Private
memories, subject to the token's scopes.** That includes a group session
authorized by an org admin. The spec
approves this (Decision 2), and the app mirrors memory content. A member acting
as themselves can read only memories they were granted, or memories in the
shared space.

## Storage

| Audience | Space | Policy |
| --- | --- | --- |
| Everyone | `at:space/<org>/network.habitat.memory.space/self` (created lazily) | `org.atgrp.policy`, `member` read + write |
| Private | `.../network.habitat.memory.space/<tid>` | `network.habitat.relationspace.policy`; creator is `manager` |
| Specific people | same as Private | plus each chosen member as `reader` |

The `network.habitat.memory.note` record (`title`, `content`, `createdBy`,
`createdAt`, `client`) is written to the **creator's repo** in that space under
the stage's rkey. keyval holds only temporary state: drafts and commit markers.

## Stage lifecycle

- `Stage` validates the draft, checks the creator is an org member, and keeps it
  in keyval for 15 minutes (`StageTTL`). The per-memory space key and the record
  rkey are fixed here.
- `Commit(id, actor, audience)` saves it. The actor must be the creator and
  still a member. Audiences are `Everyone`, `Private`, or `Members`. For
  `Members`, the creator and duplicates are dropped, an empty list is
  `ErrNoMembers`, and non-members are `ErrNotMember`.
- On success the draft's content is dropped and the entry becomes a "committed,
  here is the URI" marker with a fresh TTL.
- `Status` reports pending or committed (with the URI); a missing, expired or
  discarded stage is `ErrNotFound`. `Discard` drops a pending stage and does
  nothing to a committed one. All three return `ErrNotCreator` to anyone but
  the creator.

## Idempotency

Idempotency comes from the keys fixed at stage time (space key, rkey), not from
any state a commit builds up. Space creation tolerates "already exists", and
`PutRecord` writes the same rkey, so a retry after a partial failure with the
same audience finishes into the same space and record. Committing a committed
stage returns the same URI.

A retry may pick a different audience. Before writing, a commit saves the space
it is about to write into (the stage's target); a later commit whose audience
lives in another space (the shared `self` space versus the memory's own) first
deletes the record the earlier attempt may have left there. So a commit to
Everyone that wrote its record but failed to mark the stage, retried as Private
or Members, does not leave a copy readable by the whole org.

One commit lock per stage, shared by `Commit` and `Discard`, rejects a
concurrent call with `ErrCommitInProgress` (it expires after a minute if a
process dies). On a retry, relations are reconciled before the record is
written: readers the creator dropped since the earlier attempt are revoked, so
a narrower retry never leaves them able to read.

## Search and the app

`network.habitat.memory.note` is in `searchconfig.DefaultCollections`; search
scopes by space read access. The app (`typescript/apps/app`) mirrors memories
into D1 tables `memories` and `memory_access`. Only grants written in the org's
own repo count, and the author is the record's repo, never its `createdBy`.
The Memories page filters in the server query, not the client.
