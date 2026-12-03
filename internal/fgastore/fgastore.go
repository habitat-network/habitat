package fgastore

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"log/slog"

	"github.com/pressly/goose/v3"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/openfga/assets"
	"github.com/openfga/openfga/pkg/server"
	"github.com/openfga/openfga/pkg/storage"
	"github.com/openfga/openfga/pkg/storage/memory"
	"github.com/openfga/openfga/pkg/storage/postgres"
	"github.com/openfga/openfga/pkg/storage/sqlcommon"
	"github.com/openfga/openfga/pkg/storage/sqlite"
	"github.com/openfga/openfga/pkg/tuple"
)

var _ Store = (*FGA)(nil)

// Tuple represents a relationship tuple (used as contextual tuples in requests).
type Tuple struct {
	User     string
	Relation string
	Object   string
}

type Store interface {
	Check(
		ctx context.Context,
		user, relation, object string,
		contextualTuples ...Tuple,
	) (bool, error)
	Write(ctx context.Context, user, relation, object string) error
	Delete(ctx context.Context, user, relation, object string) error
	ListObjects(
		ctx context.Context,
		user, relation, objectType string,
		contextualTuples ...Tuple,
	) ([]string, error)
	ListUsers(
		ctx context.Context,
		object, relation string,
		contextualTuples ...Tuple,
	) ([]string, error)
	Read(ctx context.Context, filter Tuple) ([]Tuple, error)
	Close() error
	WriteRaw(ctx context.Context, req *openfgav1.WriteRequest) error
}

type FGA struct {
	ds      storage.OpenFGADatastore
	svr     *server.Server
	storeID string
}

// migrationOptions configures the goose provider that applies OpenFGA's own
// schema migrations.
//
// goose providers include every Go migration registered globally with
// goose.AddMigrationContext unless told not to, and pear's migrations register
// themselves that way. Without WithDisableGlobalRegistry, this provider ran
// pear's Go migrations against the shared database and recorded them in
// fga_goose_db_version, so a pear migration merged with an older version than
// one already deployed failed FGA startup as an out-of-order migration.
//
// Databases set up before that fix still hold pear's versions in
// fga_goose_db_version, all far above OpenFGA's own (1, 2, ...). goose ignores
// recorded versions it has no migration for, but a later OpenFGA upgrade would
// add versions below them, so out-of-order migrations are allowed here: OpenFGA
// numbers its migrations in sequence, so this only lets those new ones apply.
func migrationOptions() []goose.ProviderOption {
	return []goose.ProviderOption{
		goose.WithTableName("fga_goose_db_version"),
		goose.WithDisableGlobalRegistry(true),
		goose.WithAllowOutofOrder(true),
	}
}

func NewPostgres(ctx context.Context, uri string) (*FGA, error) {
	db, err := goose.OpenDBWithDriver("pgx", uri)
	if err != nil {
		return nil, fmt.Errorf("fgastore open db: %w", err)
	}
	// postgres.New below will open its own connection
	defer func() {
		if err := db.Close(); err != nil {
			slog.WarnContext(ctx, "fgastore close db", "err", err)
		}
	}()
	pgFS, err := fs.Sub(assets.EmbedMigrations, assets.PostgresMigrationDir)
	if err != nil {
		return nil, fmt.Errorf("fgastore migration fs: %w", err)
	}
	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		db,
		pgFS,
		migrationOptions()...,
	)
	if err != nil {
		return nil, fmt.Errorf("fgastore migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("fgastore postgres migrations: %w", err)
	}
	ds, err := postgres.New(uri, &sqlcommon.Config{
		MaxTuplesPerWriteField: storage.DefaultMaxTuplesPerWrite,
		MaxTypesPerModelField:  storage.DefaultMaxTypesPerAuthorizationModel,
	})
	if err != nil {
		return nil, fmt.Errorf("fgastore postgres: %w", err)
	}
	return newFromDS(ctx, ds)
}

func NewSQLite(ctx context.Context, uri string) (*FGA, error) {
	preparedURI, err := sqlite.PrepareDSN(uri)
	if err != nil {
		return nil, fmt.Errorf("fgastore prepare dsn: %w", err)
	}
	db, err := goose.OpenDBWithDriver("sqlite", preparedURI)
	if err != nil {
		return nil, fmt.Errorf("fgastore open db: %w", err)
	}
	// sqlite.New below will open its own connection
	defer func() {
		if err := db.Close(); err != nil {
			slog.WarnContext(ctx, "fgastore close db", "err", err)
		}
	}()
	sqliteFS, err := fs.Sub(assets.EmbedMigrations, assets.SqliteMigrationDir)
	if err != nil {
		return nil, fmt.Errorf("fgastore migration fs: %w", err)
	}
	provider, err := goose.NewProvider(
		goose.DialectSQLite3,
		db,
		sqliteFS,
		migrationOptions()...,
	)
	if err != nil {
		return nil, fmt.Errorf("fgastore migration provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("fgastore sqlite migrations: %w", err)
	}
	ds, err := sqlite.New(uri, &sqlcommon.Config{
		MaxTuplesPerWriteField: storage.DefaultMaxTuplesPerWrite,
		MaxTypesPerModelField:  storage.DefaultMaxTypesPerAuthorizationModel,
	})
	if err != nil {
		return nil, fmt.Errorf("fgastore sqlite: %w", err)
	}
	return newFromDS(ctx, ds)
}

func NewMemory(ctx context.Context) (*FGA, error) {
	ds := memory.New()
	return newFromDS(ctx, ds)
}

func newFromDS(ctx context.Context, ds storage.OpenFGADatastore) (*FGA, error) {
	svr, err := server.NewServerWithOpts(
		server.WithDatastore(ds),
		server.WithContext(ctx),
	)
	if err != nil {
		return nil, fmt.Errorf("new server: %w", err)
	}
	storeID, err := findOrCreateStore(ctx, svr)
	if err != nil {
		return nil, err
	}
	return &FGA{ds: ds, svr: svr, storeID: storeID}, nil
}

func findOrCreateStore(ctx context.Context, svr *server.Server) (string, error) {
	listResp, err := svr.ListStores(ctx, &openfgav1.ListStoresRequest{Name: "habitat"})
	if err != nil {
		return "", fmt.Errorf("list stores: %w", err)
	}
	var storeID string
	if stores := listResp.GetStores(); len(stores) > 0 {
		storeID = stores[0].GetId()
	} else {
		createResp, err := svr.CreateStore(ctx, &openfgav1.CreateStoreRequest{Name: "habitat"})
		if err != nil {
			return "", fmt.Errorf("create store: %w", err)
		}
		storeID = createResp.GetId()
	}
	// Write the current auth model even for an existing store so model changes
	// (e.g. new relations or type restrictions) take effect on restart rather
	// than only when the store is first created. OpenFGA versions models and
	// uses the latest by default, and existing tuples stay valid because the
	// model only ever grows, so this is safe in practice.
	model := authModel()
	if _, err := svr.WriteAuthorizationModel(ctx, &openfgav1.WriteAuthorizationModelRequest{
		StoreId:         storeID,
		SchemaVersion:   model.GetSchemaVersion(),
		TypeDefinitions: model.GetTypeDefinitions(),
	}); err != nil {
		return "", fmt.Errorf("write auth model: %w", err)
	}
	return storeID, nil
}

func (f *FGA) Check(
	ctx context.Context,
	user, relation, object string,
	contextualTuples ...Tuple,
) (bool, error) {
	resp, err := f.svr.Check(ctx, &openfgav1.CheckRequest{
		StoreId: f.storeID,
		TupleKey: &openfgav1.CheckRequestTupleKey{
			User:     user,
			Relation: relation,
			Object:   object,
		},
		ContextualTuples: &openfgav1.ContextualTupleKeys{
			TupleKeys: toTupleKeys(contextualTuples),
		},
	})
	if err != nil {
		return false, fmt.Errorf("check: %w", err)
	}
	return resp.GetAllowed(), nil
}

func (f *FGA) ListObjects(
	ctx context.Context,
	user, relation, objectType string,
	contextualTuples ...Tuple,
) ([]string, error) {
	resp, err := f.svr.ListObjects(ctx, &openfgav1.ListObjectsRequest{
		StoreId:  f.storeID,
		User:     user,
		Relation: relation,
		Type:     objectType,
		ContextualTuples: &openfgav1.ContextualTupleKeys{
			TupleKeys: toTupleKeys(contextualTuples),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("list objects: %w", err)
	}
	return resp.GetObjects(), nil
}

func (f *FGA) ListUsers(
	ctx context.Context,
	object, relation string,
	contextualTuples ...Tuple,
) ([]string, error) {
	objType, objID, ok := strings.Cut(object, ":")
	if !ok {
		return nil, fmt.Errorf("invalid object format %q: expected type:id", object)
	}
	resp, err := f.svr.ListUsers(ctx, &openfgav1.ListUsersRequest{
		StoreId:  f.storeID,
		Object:   &openfgav1.Object{Type: objType, Id: objID},
		Relation: relation,
		UserFilters: []*openfgav1.UserTypeFilter{
			{Type: TypeUser},
		},
		ContextualTuples: toTupleKeys(contextualTuples),
	})
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	users := make([]string, len(resp.GetUsers()))
	for i, u := range resp.GetUsers() {
		if obj := u.GetObject(); obj != nil {
			users[i] = obj.GetType() + ":" + obj.GetId()
		}
	}
	return users, nil
}

func (f *FGA) Write(ctx context.Context, user, relation, object string) error {
	_, err := f.svr.Write(ctx, &openfgav1.WriteRequest{
		StoreId: f.storeID,
		Writes: &openfgav1.WriteRequestWrites{
			TupleKeys: []*openfgav1.TupleKey{tuple.NewTupleKey(object, relation, user)},
		},
	})
	return err
}

func (f *FGA) Delete(ctx context.Context, user, relation, object string) error {
	_, err := f.svr.Write(ctx, &openfgav1.WriteRequest{
		StoreId: f.storeID,
		Deletes: &openfgav1.WriteRequestDeletes{
			TupleKeys: []*openfgav1.TupleKeyWithoutCondition{
				tuple.TupleKeyToTupleKeyWithoutCondition(tuple.NewTupleKey(object, relation, user)),
			},
		},
	})
	return err
}

func (f *FGA) Close() error {
	f.svr.Close()
	f.ds.Close()
	return nil
}

// Read returns all stored tuples matching the given filter (empty fields are wildcards).
func (f *FGA) Read(ctx context.Context, filter Tuple) ([]Tuple, error) {
	var tupleKey *openfgav1.ReadRequestTupleKey
	if filter.User != "" || filter.Relation != "" || filter.Object != "" {
		tupleKey = &openfgav1.ReadRequestTupleKey{
			User:     filter.User,
			Relation: filter.Relation,
			Object:   filter.Object,
		}
	}
	resp, err := f.svr.Read(ctx, &openfgav1.ReadRequest{
		StoreId:  f.storeID,
		TupleKey: tupleKey,
	})
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	tuples := make([]Tuple, 0, len(resp.GetTuples()))
	for _, t := range resp.GetTuples() {
		if k := t.GetKey(); k != nil {
			tuples = append(tuples, Tuple{
				User:     k.GetUser(),
				Relation: k.GetRelation(),
				Object:   k.GetObject(),
			})
		}
	}
	return tuples, nil
}

// WriteRaw implements [Store].
func (f *FGA) WriteRaw(ctx context.Context, req *openfgav1.WriteRequest) error {
	req.StoreId = f.storeID
	_, err := f.svr.Write(ctx, req)
	return err
}

// toTupleKeys converts domain Tuples to OpenFGA TupleKey pointers.
func toTupleKeys(tuples []Tuple) []*openfgav1.TupleKey {
	if len(tuples) == 0 {
		return nil
	}
	keys := make([]*openfgav1.TupleKey, len(tuples))
	for i, ct := range tuples {
		keys[i] = tuple.NewTupleKey(ct.Object, ct.Relation, ct.User)
	}
	return keys
}
