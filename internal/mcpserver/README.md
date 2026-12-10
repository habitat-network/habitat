# internal/mcpserver

Pear's MCP server: the `get_context` search tool, `get_record`, connected-app
tools, and `create_memory`. This file covers `create_memory` (`memory.go`); the
storage and idempotency model is in [../memory/README.md](../memory/README.md),
the rationale in
[the design spec](../../docs/superpowers/specs/2026-12-10-mcp-memories-design.md).

## create_memory flow

Input is `content`, an optional `title`, and an optional `audience`:
`everyone`, `private` or `members`, with `members` listing handles or DIDs.
The model sets `audience` only when the user said who should see the memory.
The tool acts as the request's session (`sessionAt`).

**With `audience`**, the tool checks it before staging anything: an unknown
value, `members` without audience `members`, an empty list, or a handle that
doesn't resolve is a tool error, and nothing is staged. It then stages and
commits at once, without asking. If the commit fails (for example, someone in
`members` isn't in the org), the draft is discarded and the error says why, so
the model can fix its arguments and call again.

**Without `audience`**, the tool stages a draft, then branches on the client's
elicitation capabilities:

| Client | Result |
| --- | --- |
| No elicitation | Saved **Private**; the result says the client can't ask. |
| Form | Form: "Everyone in <org>", "Private", and "Specific people…" only if the client also supports URL mode. Decline or cancel discards the draft. |
| URL only | Straight to the share page. |

"Specific people…" sends the user, through URL elicitation
(`elicitationId` = stage ID), to `<pear origin>/ui/memory/share?id=<stageID>`.
The tool waits up to 5 minutes (polling the stage, and stopping if the request
is cancelled). If the user finishes, it returns the URI; if the stage expired or
was cancelled it says nothing was saved; on timeout it says the memory will be
saved when they finish the page. The page commits on its own either way.

## Protocol versions

The handler is written in multi-round-trip style: a call returns
`InputRequests` with `RequestState` = stage ID, and the retry carries
`InputResponses`; `nextMemoryStep` is the state machine. pear's MCP endpoint is
stateful, so clients negotiate **2025-11-25**, and the SDK fulfils the input
requests through server-initiated elicitation inside the call. Protocol
2026-07-28 would need a stateless endpoint; the tests exercise that path
against a separate stateless server only.

## Audit log

The audit middleware records every tool call's arguments, and org admins can
see them. `create_memory` arguments are redacted first (`audit.go`,
`redactMemoryArguments`): content becomes `[redacted, N bytes]` and any title
`[redacted]`, so a private memory's text never reaches admins through the log.
An `audience` the model chose is kept, and `members` becomes a count.

## Access

The org owns every memory space, so an org credential, including a group
session authorized by an org admin, can read Private memories, subject to the
token's scopes (spec Decision 2).
A member acting as themselves reads only what they were granted or what is in
the shared space.

## Testing

The package tests use testcontainers and run in CI only. Rerun
`integration/mcp-evals` by hand after changing tool descriptions or server
instructions; it uses model quota and is not part of `moon ci`.
