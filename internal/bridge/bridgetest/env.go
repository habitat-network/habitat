// Package bridgetest is the test environment for bridge connectors and the
// kit: the host's real stores on a throwaway database, a group with members,
// and a connection whose job holds an open fence.
package bridgetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	habitat_db "github.com/habitat-network/habitat/internal/db"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	notify_testutil "github.com/habitat-network/habitat/internal/notify/testutil"
	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// Domain is the email domain mapped to the group.
	Domain = "acme.test"
	// SourceName is the source of the environment's connections.
	SourceName = "fake"
	// ChannelType and FolderType are the space types the environment's
	// connector declares.
	ChannelType = syntax.NSID("network.habitat.bridge.fake.channel")
	FolderType  = syntax.NSID("network.habitat.bridge.fake.folder")
)

// Person is someone with an account, and the email it was provisioned for.
type Person struct {
	DID   syntax.DID
	Email emaildomain.Email
}

// Env is one group on the host's real stores, with a connection.
type Env struct {
	t *testing.T

	DB       *gorm.DB
	Spaces   *spaces.Store
	Groups   *atgrp.Store
	Emails   *emaildomain.Store
	Store    *bridge.Store
	Enforcer *spacepolicy.Enforcer
	// Perms answers relationship tuples (OpenFGA), as pear's relationship
	// methods and role checks read them.
	Perms perms.Store
	// Notifier records what the spaces store notified, in order.
	Notifier *notify_testutil.TestNotifier
	// Deps are the kit's dependencies.
	Deps bridge.Deps
	// Queue is the River queue bridge jobs go to, the [bridge.Observer]'s
	// included. Its workers are registered before the group is made, and work
	// with the environment's [Host] once [NewHost] made it. It does not run
	// unless a test runs it.
	Queue *jobs.Queue
	// Links writes link records through Spaces, which has the observer.
	Links *bridge.LinkStore
	// Minter mints identities for Deps.Resolver, the link resolver, as
	// identity.EmailResolver does.
	Minter *FakeMinter
	// host is the host Queue's workers work with.
	host atomic.Pointer[bridge.Host]
	// MemberManager is memberspace's manager, which Deps.Members wraps.
	MemberManager *manager.Manager

	// Group is the group, and Admin its creator, who holds the admin role.
	Group syntax.DID
	Admin syntax.DID
	// Ana, Bo and Cy are members of the group. Dee has an account under the
	// group's email domain but is not a member. Eve is a member whose email
	// is at another domain: no account was provisioned for it, and nothing
	// links it until a test does.
	Ana, Bo, Cy, Dee, Eve Person

	// Conn is the environment's connection, SpaceTypes the space types its
	// connector declares, and Fence its job's fence.
	Conn       bridge.Connection
	SpaceTypes []syntax.NSID
	Fence      *Fence
}

// newDB returns a fresh database with the tables the environment's stores
// use: on the Postgres server named by keyvaltest.PGURLEnv when it is set,
// otherwise on SQLite.
func newDB(t *testing.T) *gorm.DB {
	t.Helper()
	models := [][]any{
		spaces.Models(), hive.Models(), memberspace.Models(), emaildomain.Models(),
		bridge.Models(),
	}
	if os.Getenv(keyvaltest.PGURLEnv) == "" {
		return db_testutil.NewDB(t, models...)
	}
	d := keyvaltest.NewDB(t)
	require.NoError(t, habitat_db.Migrate(t.Context(), d, nil, models...))
	return d
}

// NewEnv returns a fresh environment on its own database: Postgres when
// keyvaltest.PGURLEnv is set, SQLite otherwise.
func NewEnv(t *testing.T) *Env {
	t.Helper()
	ctx := t.Context()
	db := newDB(t)
	fga, err := fgastore.NewMemory(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = fga.Close() })
	notifier := &notify_testutil.TestNotifier{}
	// The queue and its workers exist before the first write: the observer
	// inserts jobs from the group's own writes, and River refuses a job of a
	// kind with no worker.
	require.NoError(t, jobs.Migrate(ctx, db))
	queue, err := jobs.New(db,
		append(bridge.QueueOptions(), jobs.WithPollInterval(100*time.Millisecond))...)
	require.NoError(t, err)
	var e *Env
	bridge.RegisterWorkers(queue, func() *bridge.Host { return e.host.Load() })
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(db), spaces_testutil.WithFGA(fga),
		spaces_testutil.WithNotifier(notifier),
		spaces_testutil.WithWriteObserver(bridge.NewObserver(queue)))
	hve, err := hive.NewHive("example.com", "pear.example.com", db)
	require.NoError(t, err)
	groups := atgrp.NewStore(db, store)
	permStore := perms.NewStore(db, store, fga, groups)
	memberStore := memberspace.NewStore(db)
	publisher := memberspace.NewPublisher(store, memberStore)
	registry, err := policies.NewRegistry(policies.Deps{
		Spaces:      store,
		Members:     memberStore,
		MemberHooks: publisher,
		Roles:       permStore,
		Managing:    managedspace.Disabled{},
		Groups:      groups,
	})
	require.NoError(t, err)
	bridgeStore := bridge.NewStore(db)
	memberManager := manager.NewManager(db, store, permStore, memberStore, publisher)
	emails, err := emaildomain.NewStore(db)
	require.NoError(t, err)

	links := bridge.NewLinkStore(db, store, groups)
	minter := NewFakeMinter(emails)
	e = &Env{
		t:        t,
		Queue:    queue,
		Links:    links,
		Minter:   minter,
		Notifier: notifier,
		DB:       db,
		Spaces:   store,
		Groups:   groups,
		Emails:   emails,
		Store:    bridgeStore,
		Perms:    permStore,
		Enforcer: policies.NewEnforcer(registry, store, permStore, "did:web:pear.example.com").
			WithGate(bridge.NewGate(bridgeStore, groups)),
		Deps: bridge.Deps{
			DB:        db,
			Store:     bridgeStore,
			Spaces:    store,
			Lifecycle: spacepolicy.NewLifecycle(db, store, registry, perms.SpaceCleanup(permStore)),
			Groups:    groups,
			Members: func(tx *gorm.DB) bridge.MemberLists {
				return memberManager.WithTx(tx)
			},
			Resolver:  bridge.NewLinkResolver(links, emails, minter),
			Links:     links,
			Blobs:     spaces_testutil.NewTestBlobStore(t),
			SecretKey: encrypt.TestKey,
			Relations: permStore,
		},
		MemberManager: memberManager,
		Admin:         "did:plc:admin",
		Ana:           Person{DID: "did:plc:ana", Email: "ana@" + Domain},
		Bo:            Person{DID: "did:plc:bo", Email: "bo@" + Domain},
		Cy:            Person{DID: "did:plc:cy", Email: "cy@" + Domain},
		Dee:           Person{DID: "did:plc:dee", Email: "dee@" + Domain},
		Eve:           Person{DID: "did:plc:eve", Email: "eve@elsewhere.org"},
		SpaceTypes:    []syntax.NSID{ChannelType, FolderType},
		Fence:         &Fence{},
	}

	e.Group, err = atgrp.NewProvisioner(db, store, hve).CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  "acme",
		Creator: e.Admin,
		About:   atgrp_api.OrgAtgrpAbout{DisplayName: "Acme"},
	})
	require.NoError(t, err)
	require.NoError(
		t,
		emails.CreateDomainMapping(ctx, Domain, e.Group, emaildomain.LoginMethodGoogle),
	)
	for _, p := range []Person{e.Ana, e.Bo, e.Cy, e.Dee} {
		require.NoError(t, emails.Provision(ctx, p.Email, e.Group, p.DID))
	}
	for _, p := range []Person{e.Ana, e.Bo, e.Cy, e.Eve} {
		e.AddMember(p.DID)
	}
	e.Conn = e.NewConnection()
	return e
}

// NewConnection creates another connection of the group, from the same
// source, through the store: [bridge.Host.CreateConnection] would refuse
// it, as a group has one connection per source, but the kit and the jobs
// do not depend on that.
func (e *Env) NewConnection() bridge.Connection {
	e.t.Helper()
	conn := bridge.Connection{
		ID:         bridge.NewConnectionID(),
		Group:      e.Group,
		Source:     SourceName,
		Name:       "Fake",
		Enabled:    true,
		AccessMode: bridge.AccessModeMirror,
		CreatedAt:  time.Now(),
	}
	require.NoError(e.t, e.Store.CreateConnection(e.t.Context(), conn))
	return conn
}

// DropConn deletes the environment's own connection, which nothing has
// used yet, for a test that connects the source itself through the host: a
// group has one connection per source ([bridge.Host.CreateConnection]).
func (e *Env) DropConn() {
	e.t.Helper()
	require.NoError(e.t, e.DB.Delete(&bridge.Connection{}, "id = ?", e.Conn.ID).Error)
	e.Conn = bridge.Connection{}
}

// Kit returns a kit for the environment's connection, fenced by e.Fence.
func (e *Env) Kit() *bridge.Kit {
	return e.KitFor(e.Conn, e.Fence)
}

// KitFor returns a kit for conn, fenced by fence, declaring e.SpaceTypes.
func (e *Env) KitFor(conn bridge.Connection, fence bridge.Fence) *bridge.Kit {
	return bridge.NewKit(e.Deps, conn, e.SpaceTypes, fence, time.Now().Add(time.Hour))
}

// CloseFence makes every later write of e.Kit() fail with [bridge.ErrFenced].
func (e *Env) CloseFence() { e.Fence.Close() }

// AddMember admits did to the group with its default roles, confirmed.
func (e *Env) AddMember(did syntax.DID) {
	e.t.Helper()
	require.NoError(e.t, e.Groups.Admit(e.t.Context(), e.Group, did))
}

// RemoveMember takes did out of the group, as leaving does.
func (e *Env) RemoveMember(did syntax.DID) {
	e.t.Helper()
	require.NoError(e.t, e.Groups.Leave(e.t.Context(), e.Group, did))
}

// CanRead reports whether did may read space, through the real enforcer with
// the bridge gate. A space that does not exist, or was deleted, is readable
// by nobody.
func (e *Env) CanRead(did syntax.DID, space habitat_syntax.SpaceURI) bool {
	e.t.Helper()
	return e.authorize(did, space, spacepolicy.ActionRead)
}

// CanWrite reports whether did may write in space, as [Env.CanRead] does for
// reading.
func (e *Env) CanWrite(did syntax.DID, space habitat_syntax.SpaceURI) bool {
	e.t.Helper()
	return e.authorize(did, space, spacepolicy.ActionWrite)
}

func (e *Env) authorize(
	did syntax.DID, space habitat_syntax.SpaceURI, action spacepolicy.Action,
) bool {
	e.t.Helper()
	decision, err := e.Enforcer.Authorize(e.t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: did}, Action: action,
	})
	if errors.Is(err, spaces.ErrSpaceNotFound) || errors.Is(err, spacepolicy.ErrSpaceDeleted) {
		return false
	}
	require.NoError(e.t, err)
	return decision.Allowed
}

// Snapshot returns every row of every table, for checking that something
// changed nothing.
func (e *Env) Snapshot() map[string][]map[string]any {
	e.t.Helper()
	listTables := `SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`
	order := "rowid"
	if e.DB.Name() == "postgres" {
		listTables = `SELECT tablename FROM pg_tables
			WHERE schemaname = current_schema() ORDER BY tablename`
		order = "t::text"
	}
	var tables []string
	require.NoError(e.t, e.DB.Raw(listTables).Scan(&tables).Error)
	snap := make(map[string][]map[string]any, len(tables))
	for _, table := range tables {
		var rows []map[string]any
		require.NoError(e.t, e.DB.Raw(
			fmt.Sprintf(`SELECT * FROM %q AS t ORDER BY %s`, table, order),
		).Scan(&rows).Error)
		snap[table] = rows
	}
	return snap
}

// Fence is a [bridge.Fence] that is open until closed.
type Fence struct{ closed atomic.Bool }

// Check implements [bridge.Fence].
func (f *Fence) Check(context.Context, *gorm.DB) error {
	if f.closed.Load() {
		return bridge.ErrFenced
	}
	return nil
}

// Close makes every later Check fail.
func (f *Fence) Close() { f.closed.Store(true) }

// Open lets writes through again after [Fence.Close].
func (f *Fence) Open() { f.closed.Store(false) }
