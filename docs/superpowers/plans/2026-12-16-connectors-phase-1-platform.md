# Connectors phase 1: platform support in pear — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pear lets an external connector, holding an ordinary group account
session, create and manage group-owned memberspaces and relationspaces of its
own space types, read members' identity links, and be paused or removed by an
admin.

**Architecture:** No connector host. Each item is a change to an existing
pear path: the group-session branch of `createSpace`, the memberspace and
relationship handlers, a new host-written identity space, and admin methods
over OAuth grants. Everything is exercised over XRPC with a group session.

**Tech Stack:** Go, `internal/{atgrp,authn,pearserver,spaces,spacepolicy}`,
Postgres and SQLite test stores, `internal/pearserver` testutil.

**Spec:** `docs/superpowers/specs/2026-12-15-external-connectors-design.md`
(P1–P4). Findings: `docs/superpowers/plans/2026-12-16-connectors-findings.md`.

## Global Constraints

- A group session acts as the space's authority: `putMembers`,
  `removeMembers`, `listMembers`, `deleteSpace` and the relationship
  endpoints accept it on a group-owned space (owner, 2026-12-16).
- The session stays tied to its authorizing admin; no installation concept.
- Departed members may stay in member lists and relations; no cleanup.
- Source groups are spaces, not roles: nothing here lets a group session
  write roles or memberships it could not write today.
- Space types stay exact in scopes (no prefix wildcards).
- Follow `.claude/rules/go-conventions.md`; TDD with the go-tdd skill.

## Review Focus

1. A group session whose admin's roles lack `manage=update` on the space
   tries `putMembers` → refused with `NotAuthorized`, nothing written
   (Task 1, `TestGroupSessionPutMembersNeedsAdminManage`).
2. A group session adds a member DID that is not a group member to a
   memberspace → refused (`InvalidRequest`), since readers must be members
   (Task 1, `TestGroupSessionPutMembersRejectsNonMember`). **(call)** Today
   pear accepts it (findings 29).
3. A space type the session's scope does not name → `createSpace` refused
   even though the admin could create it (Task 1,
   `TestGroupSessionCreateMemberspaceNeedsScope`).
4. Identity-link read by a session without the scope → empty result, not an
   error, so existence is not revealed (Task 3,
   `TestIdentityLinksNeedScope`).
5. A paused connector's session calls `applyWrites` → refused with
   `ClientPaused` and members of its spaces read nothing (Task 4,
   `TestPausedClientRefusedAndSpacesClosed`).

---

## File structure

- `internal/pearserver/space_create_space.go` — group-session memberspace /
  relationspace creation (verify, then fix if needed).
- `internal/pearserver/memberspace_members.go` — member changes by the group.
- `internal/pearserver/relationship_*.go` — relations by the group.
- `internal/identity/links.go` (new) — identity space and link records.
- `internal/oauthserver` + `internal/atgrp` — pause and removal of a client
  grant for a group.
- Tests next to each file, plus `internal/pearserver/group_connector_test.go`
  (new) holding the end-to-end XRPC scenario.

### Task 1: Group sessions own memberspaces (verified 2026-12-16: works on main)

The reference connector e2e exercised every call below with a group session
and no pear change (findings 28). What remains is the Go scenario test as a
regression guard, and the owner's call on non-member readers (findings 29).

**Files:** Test: `internal/pearserver/group_connector_test.go`; Modify (only
if a test fails): `space_create_space.go`, `memberspace_members.go`,
`internal/authn/caller_group_session.go`.

**Interfaces:** Produces: the XRPC behaviour the SDK relies on —
`createSpace` with a memberspace policy and no members, `putMembers` /
`removeMembers` / `listMembers` / `deleteSpace` / `applyWrites` on it, all
with a group session.

- [ ] **Step 1: Write the scenario test** `TestGroupSessionOwnsMemberspace`:
      group session (admin authorizer, scope naming
      `space:com.example.connector.channel?collection=com.example.connector.message&action=create&action=update&action=delete&manage=create&manage=update&manage=delete`)
      creates `com.example.connector.channel/C1` with `{type: memberspace,
members: []}`; a second member reads nothing; `putMembers` adds them with
      read; they read a record written by `applyWrites`; `removeMembers`; they
      read nothing; `deleteSpace` succeeds.
- [ ] **Step 2: Run it.** `go test ./internal/pearserver -run TestGroupSessionOwnsMemberspace -v`.
      Record PASS/FAIL per call in the findings log.
- [ ] **Step 3: Fix only what fails**, keeping the rule that the session is
      limited by its authorizer's live roles.
- [ ] **Step 4: Add the Review Focus tests 1–3** and make them pass.
- [ ] **Step 5: Commit.**

### Task 2: Group sessions own relationspaces

Same shape as Task 1 for `{type: relationspace}` with `setUserRelation`,
`setSpaceRelation` (subject: another of the connector's memberspaces),
`deleteRelation`. Depends on the access-tables plan
(`2026-12-12-access-index-syncer.md`) for transactional relations; if that
has not landed, this task records the gap and stops.

- [ ] Test `TestGroupSessionOwnsRelationspace`: folder space F (memberspace,
      member A), file space X (relationspace) with `spaceRelation{subject: F,
subjectAccess: read, access: [read]}`; A reads X; removing A from F
      removes A's read on X.
- [ ] Run, fix, commit.

### Task 3: Identity links as readable records

**Files:** Create `internal/identity/links.go` + test; lexicon
`lexicons/network/habitat/identity/link.json` (port from the old branch).

**Interfaces:** Produces: space `network.habitat.identity/self` per group,
host-written; records `network.habitat.identity.link`
`{member: did, kind: "email"|"account", email?, source?, account?,
method, issuer?, attestedBy, createdAt}`, key = hash of the identity.
A group session reads it with scope `space:network.habitat.identity?action=read`.

- [ ] Write the host writer: on verified email sign-in, put a link record;
      on member removal, nothing (owner: dangling is fine).
- [ ] Test the read path with and without the scope (Review Focus 4) and
      that `applyWrites` by any session into the space is refused.
- [ ] Commit.

### Task 4: Pause and remove a connector

**Files:** `internal/atgrp/app_access.go` (new or existing
`RecordAppAccess` owner), `internal/oauthserver`, admin XRPC
`network.habitat.admin.pauseApp` / `resumeApp` / `removeApp` **(call on
names)**.

- [ ] Pause: mark the (group, client) grant paused; token validation refuses
      its sessions with `ClientPaused`; every space whose type is in the
      client's registered space types is closed (the closed flag from the
      access-tables work) until resume.
- [ ] Remove: revoke the client's sessions; with `deleteSpaces: true`,
      enqueue a River job that deletes every space of the client's types in
      batches of 500.
- [ ] Tests: Review Focus 5; removal deletes 1,200 spaces in three batches.
- [ ] Commit.
