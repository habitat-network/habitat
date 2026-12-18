// Package access keeps who may reach each space in pear's own database, as
// grant rows written in the same transaction as the change that causes them,
// and answers checks and lists over them ([Queries]).
//
// # Tables
//
//   - space_grants: one row per space, access and subject. The access is one
//     of read, create, update, delete, manage:update and manage:delete, or
//     "*" on the authority's row, which every space has and which stands for
//     all six. A subject is a user, the public, the holders of a role in an
//     Atmosphere Group, or everyone holding an access on another space.
//   - space_write_blocks: the members a memberspace with publicWrite lists
//     with write false. A public write grant does not reach them.
//   - role_assignees: who holds each role of each Atmosphere Group.
//
// Only the [Projector] writes the tables, and only inside the caller's
// transaction, so a committed change and the access it implies are never
// out of step. It stores what each space's policy states with
// [spacepolicy.Config.Grants]: memberspace's member list and public flags,
// atgrp's role grants, and relationspace's userRelation and spaceRelation
// records.
//
// # What is not modelled
//
//   - A policy's allowedApps: whether it applies depends on the client making
//     the request, which no row can say.
//   - managedspace: its managing app decides each request when it is made, so
//     its grants cannot be listed. Its spaces hold only the authority's row.
//
// So the tables answer "who may reach this space" and "which spaces may this
// user reach" for every policy but managedspace, and for a request from any
// app.
//
// # What reads them when enforcing
//
//   - relationspace checks every request against them.
//   - For a space whose authority is the host, whatever its policy, whoever
//     holds manage:delete here is an authority of the space
//     ([spacepolicy.HostedAuthorities]), and is allowed before the policy is
//     asked.
//
// Beyond those, each policy decides in its own [spacepolicy.Config.Check].
//
// # Rebuilding
//
// The tables can always be rebuilt from the spaces, their policies, member
// lists and records: `pear run reproject-access` does so in one transaction,
// with [Projector.ProjectAll]. Run it after fixing how a policy states its
// grants, or to repair tables that drifted.
package access
