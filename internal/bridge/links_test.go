package bridge_test

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// linkAt is the attestation time of the tests' links, at the millisecond
// precision a link record keeps.
var linkAt = time.Date(
	2026,
	12,
	14,
	10,
	0,
	0,
	0,
	time.UTC,
) //nolint:gochecknoglobals // test constant

func emailPrincipal(email string) bridge.Principal {
	return bridge.Principal{Kind: bridge.PrincipalEmail, Value: email}
}

func accountPrincipal(source, id string) bridge.Principal {
	return bridge.Principal{Kind: bridge.PrincipalAccount, Source: source, Value: id}
}

func newLink(env *bridgetest.Env, p bridge.Principal, subject syntax.DID) bridge.Link {
	return bridge.Link{
		Group:     env.Group,
		Principal: p,
		Subject:   subject,
		Method:    bridge.MethodOAuth,
		Issuer:    "https://slack.com",
		At:        linkAt,
	}
}

// linkChangedJobs returns the args of every bridge_link_changed job, in any
// state, oldest first.
func linkChangedJobs(t *testing.T, env *bridgetest.Env) []bridge.LinkChangedArgs {
	t.Helper()
	res, err := env.Queue.Client().JobList(t.Context(),
		river.NewJobListParams().Kinds(bridge.LinkChangedArgs{}.Kind()).First(1000))
	require.NoError(t, err)
	out := make([]bridge.LinkChangedArgs, 0, len(res.Jobs))
	for _, j := range res.Jobs {
		var args bridge.LinkChangedArgs
		require.NoError(t, json.Unmarshal(j.EncodedArgs, &args))
		out = append(out, args)
	}
	return out
}

// linkRows returns every identity_links row, ordered by group and rkey, with
// times in UTC so rows read from either dialect compare equal.
func linkRows(t *testing.T, env *bridgetest.Env) []bridge.LinkRow {
	t.Helper()
	var rows []bridge.LinkRow
	require.NoError(t, env.DB.Order(`"group", rkey`).Find(&rows).Error)
	for i := range rows {
		rows[i].At = rows[i].At.UTC()
	}
	return rows
}

func TestLinkKeyStable(t *testing.T) {
	t.Parallel()
	p := emailPrincipal("ana@acme.test")
	sum := sha256.Sum256([]byte("email:ana@acme.test"))
	want := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).
		EncodeToString(sum[:]))

	require.Equal(t, syntax.RecordKey(want), bridge.LinkKey(p))
	require.Equal(t, bridge.LinkKey(p), bridge.LinkKey(emailPrincipal("ana@acme.test")))
	require.NotEqual(t, bridge.LinkKey(p), bridge.LinkKey(emailPrincipal("bo@acme.test")))
	_, err := syntax.ParseRecordKey(want)
	require.NoError(t, err)
}

func TestNormalizePrincipal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   bridge.Principal
		want bridge.Principal
	}{
		{
			name: "email is lowercased",
			in:   emailPrincipal("Ana@Acme.com"),
			want: emailPrincipal("ana@acme.com"),
		},
		{
			name: "account is kept as is",
			in:   accountPrincipal("slack", "U1ab"),
			want: accountPrincipal("slack", "U1ab"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := bridge.NormalizePrincipal(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	for _, tc := range []struct {
		name string
		in   bridge.Principal
	}{
		{"account without source", accountPrincipal("", "U1")},
		{"account without id", accountPrincipal("slack", "")},
		{"source with a colon", accountPrincipal("sl:ack", "U1")},
		{"source too long", accountPrincipal(strings.Repeat("s", 65), "U1")},
		{"id too long", accountPrincipal("slack", strings.Repeat("u", 1025))},
		{"email without value", emailPrincipal("")},
		{"not an email", emailPrincipal("ana")},
		{"email with a display name", emailPrincipal("Ana <ana@acme.com>")},
		{
			"email with a source",
			bridge.Principal{Kind: bridge.PrincipalEmail, Source: "x", Value: "a@acme.com"},
		},
		{"unknown kind", bridge.Principal{Kind: "phone", Value: "+1555"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := bridge.NormalizePrincipal(tc.in)
			require.ErrorIs(t, err, bridge.ErrInvalidPrincipal)
		})
	}
}

func TestPutIndexesLink(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	p := accountPrincipal("slack", "U1")
	require.NoError(t, env.Links.Put(ctx, newLink(env, p, env.Ana.DID)))

	row, ok, err := env.Links.Lookup(ctx, env.Group, p)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, bridge.LinkRow{
		Group:  env.Group,
		Rkey:   bridge.LinkKey(p),
		Kind:   bridge.PrincipalAccount,
		Source: "slack",
		Value:  "U1",
		DID:    env.Ana.DID,
		Method: bridge.MethodOAuth,
		Issuer: "https://slack.com",
		At:     linkAt,
	}, linkRows(t, env)[0])
	require.Equal(t, env.Ana.DID, row.DID)
	require.Equal(t, p, row.Principal())

	// An email is looked up whatever its case.
	require.NoError(
		t,
		env.Links.Put(ctx, newLink(env, emailPrincipal("Ana@Acme.test"), env.Ana.DID)),
	)
	row, ok, err = env.Links.Lookup(ctx, env.Group, emailPrincipal("ANA@acme.test"))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "ana@acme.test", row.Value)

	rows, err := env.Links.ForSubject(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	rows, err = env.Links.ForSubject(ctx, env.Group, env.Bo.DID)
	require.NoError(t, err)
	require.Empty(t, rows)

	_, ok, err = env.Links.Lookup(ctx, env.Group, accountPrincipal("slack", "U2"))
	require.NoError(t, err)
	require.False(t, ok)

	// The record is in the group's repo, in its identity space.
	rec, err := env.Spaces.GetRecord(ctx, atgrp.IdentitySpace(env.Group), env.Group,
		habitat_syntax.IdentityLinkCollection, bridge.LinkKey(p))
	require.NoError(t, err)
	require.Equal(t, env.Ana.DID.String(), rec.Value["subject"])

	require.ElementsMatch(t, []bridge.LinkChangedArgs{
		{Group: env.Group, Principal: p},
		{Group: env.Group, Principal: emailPrincipal("ana@acme.test")},
	}, linkChangedJobs(t, env))
}

// TestPutReplacesSubject pins review focus 2: Bo linking the account Ana
// linked replaces her link, and the principal's watchers are told once.
func TestPutReplacesSubject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	p := accountPrincipal("slack", "U1")
	require.NoError(t, env.Links.Put(ctx, newLink(env, p, env.Ana.DID)))
	require.NoError(t, env.Links.Put(ctx, newLink(env, p, env.Bo.DID)))

	rows := linkRows(t, env)
	require.Len(t, rows, 1)
	require.Equal(t, env.Bo.DID, rows[0].DID)
	ana, err := env.Links.ForSubject(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.Empty(t, ana)

	// Both changes concern the same principal: jobs are unique by args, so
	// the second insert found the first still available and was skipped.
	require.Equal(t, []bridge.LinkChangedArgs{{Group: env.Group, Principal: p}},
		linkChangedJobs(t, env))
	res, err := env.Queue.Insert(ctx, bridge.LinkChangedArgs{Group: env.Group, Principal: p}, nil)
	require.NoError(t, err)
	require.True(t, res.UniqueSkippedAsDuplicate)

	// Once the job has run, the next change inserts another.
	_, err = env.Queue.Client().JobDelete(ctx, firstJobID(t, env))
	require.NoError(t, err)
	require.NoError(t, env.Links.Put(ctx, newLink(env, p, env.Ana.DID)))
	require.Len(t, linkChangedJobs(t, env), 1)
}

func firstJobID(t *testing.T, env *bridgetest.Env) int64 {
	t.Helper()
	res, err := env.Queue.Client().JobList(t.Context(),
		river.NewJobListParams().Kinds(bridge.LinkChangedArgs{}.Kind()).
			States(rivertype.JobStateAvailable).First(1))
	require.NoError(t, err)
	require.Len(t, res.Jobs, 1)
	return res.Jobs[0].ID
}

// TestPutSameSubjectTellsNobody pins that re-attesting a link to the same
// member, as a domain link written on every resolve would, inserts no job:
// nothing a connector resolves changed.
func TestPutSameSubjectTellsNobody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	p := emailPrincipal("ana@acme.test")
	l := newLink(env, p, env.Ana.DID)
	require.NoError(t, env.Links.Put(ctx, l))
	_, err := env.Queue.Client().JobDelete(ctx, firstJobID(t, env))
	require.NoError(t, err)

	l.Method = bridge.MethodOIDC
	l.Issuer = "https://accounts.google.com"
	l.At = linkAt.Add(time.Hour)
	require.NoError(t, env.Links.Put(ctx, l))
	require.Empty(t, linkChangedJobs(t, env))
	rows := linkRows(t, env)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.MethodOIDC, rows[0].Method)
	require.Equal(t, linkAt.Add(time.Hour), rows[0].At)
}

func TestDeleteRemovesRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	p := accountPrincipal("slack", "U1")

	// Deleting before anything exists, even the identity space, is a no-op.
	require.NoError(t, env.Links.Delete(ctx, env.Group, p))

	require.NoError(t, env.Links.Put(ctx, newLink(env, p, env.Ana.DID)))
	_, err := env.Queue.Client().JobDelete(ctx, firstJobID(t, env))
	require.NoError(t, err)

	require.NoError(t, env.Links.Delete(ctx, env.Group, p))
	require.Empty(t, linkRows(t, env))
	_, ok, err := env.Links.Lookup(ctx, env.Group, p)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, []bridge.LinkChangedArgs{{Group: env.Group, Principal: p}},
		linkChangedJobs(t, env))

	require.NoError(t, env.Links.Delete(ctx, env.Group, p), "deleting twice")
	require.Len(t, linkChangedJobs(t, env), 1)
}

// TestPutRefusesMalformedLinks pins that Put refuses, before writing
// anything, a link the index would not take: the lexicon cannot say which
// identity fields each kind needs, so the host checks them.
func TestPutRefusesMalformedLinks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	good := newLink(env, accountPrincipal("slack", "U1"), env.Ana.DID)
	for _, tc := range []struct {
		name   string
		change func(*bridge.Link)
		err    error
	}{
		{"email without value", func(l *bridge.Link) {
			l.Principal = emailPrincipal("")
		}, bridge.ErrInvalidPrincipal},
		{"account without source", func(l *bridge.Link) {
			l.Principal = accountPrincipal("", "U1")
		}, bridge.ErrInvalidPrincipal},
		{"account without id", func(l *bridge.Link) {
			l.Principal = accountPrincipal("slack", "")
		}, bridge.ErrInvalidPrincipal},
		{"admin method", func(l *bridge.Link) { l.Method = "admin" }, bridge.ErrInvalidLink},
		{"no method", func(l *bridge.Link) { l.Method = "" }, bridge.ErrInvalidLink},
		{"no time", func(l *bridge.Link) { l.At = time.Time{} }, bridge.ErrInvalidLink},
		{"bad subject", func(l *bridge.Link) { l.Subject = "ana" }, bridge.ErrInvalidLink},
		{"bad issuer", func(l *bridge.Link) { l.Issuer = "not a uri" }, bridge.ErrInvalidLink},
		{"not a group", func(l *bridge.Link) { l.Group = env.Ana.DID }, bridge.ErrInvalidLink},
	} {
		l := good
		tc.change(&l)
		require.ErrorIs(t, env.Links.Put(ctx, l), tc.err, tc.name)
	}
	require.Empty(t, linkRows(t, env))
	require.Empty(t, linkChangedJobs(t, env))
	exists, err := env.Spaces.CheckSpaceExists(ctx, atgrp.IdentitySpace(env.Ana.DID))
	require.NoError(t, err)
	require.False(t, exists, "no identity space made for a non-group")
}

func TestRebuildMatchesIncremental(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	for _, l := range []bridge.Link{
		newLink(env, accountPrincipal("slack", "U1"), env.Ana.DID),
		newLink(env, accountPrincipal("slack", "U2"), env.Bo.DID),
		newLink(env, emailPrincipal("cy@acme.test"), env.Cy.DID),
	} {
		require.NoError(t, env.Links.Put(ctx, l))
	}
	require.NoError(t, env.Links.Delete(ctx, env.Group, accountPrincipal("slack", "U2")))
	want := linkRows(t, env)
	require.Len(t, want, 2)
	jobs := linkChangedJobs(t, env)

	// Another group's rows are left alone.
	other := bridge.LinkRow{
		Group: "did:plc:other", Rkey: "x", Kind: bridge.PrincipalEmail, Value: "x@other.test",
		DID: "did:plc:x", Method: bridge.MethodOIDC, At: linkAt,
	}
	require.NoError(t, env.DB.Create(&other).Error)
	require.NoError(t, env.DB.Where(`"group" = ?`, env.Group).Delete(&bridge.LinkRow{}).Error)
	// A stale row Rebuild must drop.
	stale := bridge.LinkRow{
		Group: env.Group, Rkey: "stale", Kind: bridge.PrincipalEmail, Value: "old@acme.test",
		DID: env.Ana.DID, Method: bridge.MethodOIDC, At: linkAt,
	}
	require.NoError(t, env.DB.Create(&stale).Error)

	require.NoError(t, env.Links.Rebuild(ctx, env.Group))
	require.ElementsMatch(t, append(want, other), linkRows(t, env))
	require.Equal(t, jobs, linkChangedJobs(t, env), "Rebuild enqueues nothing")

	require.ErrorIs(t, env.Links.Rebuild(ctx, env.Ana.DID), bridge.ErrInvalidLink,
		"not a group")
}

// groupLocks counts, once armed, the statements that take a group's lock
// (atgrp's WithGroupTx: an advisory lock on Postgres, the members space
// row on SQLite) on db and every session made from it.
func groupLocks(t *testing.T, db *gorm.DB) (arm func(), count func() int) {
	t.Helper()
	var armed atomic.Bool
	var n atomic.Int64
	name := "test:count-group-locks"
	require.NoError(t, db.Callback().Raw().After("gorm:raw").Register(name, func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		vars := fmt.Sprint(tx.Statement.Vars...)
		if armed.Load() && (strings.Contains(vars, "habitat:atgrp:transactions") ||
			strings.Contains(sql, "SET skey = skey")) {
			n.Add(1)
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Raw().Remove(name) })
	return func() { armed.Store(true) }, func() int { return int(n.Load()) }
}

// TestPutTakesGroupLockOnlyToCreateIdentitySpace pins that a link write
// checks the group's identity space without the group's lock, and takes it
// only to create the space or heal its policy.
func TestPutTakesGroupLockOnlyToCreateIdentitySpace(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	arm, count := groupLocks(t, env.DB)
	arm()
	require.NoError(
		t,
		env.Links.Put(ctx, newLink(env, accountPrincipal("slack", "U1"), env.Ana.DID)),
	)
	require.Equal(t, 1, count(), "the first link creates the identity space")

	require.NoError(
		t,
		env.Links.Put(ctx, newLink(env, accountPrincipal("slack", "U2"), env.Bo.DID)),
	)
	wrote, err := env.Links.PutIfAbsent(
		ctx,
		newLink(env, accountPrincipal("slack", "U3"), env.Cy.DID),
	)
	require.NoError(t, err)
	require.True(t, wrote)
	require.Equal(t, 1, count(), "later links take no group lock")
	require.Len(t, linkRows(t, env), 3)
}
