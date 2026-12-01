package pearserver

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// spaceStore is the part of [spaces.Store] the space handlers serve from.
// [spaces.Store] documents each method.
type spaceStore interface {
	// Spaces
	CheckSpaceExists(ctx context.Context, uri habitat_syntax.SpaceString) (bool, error)
	ListSpaces(
		ctx context.Context,
		member syntax.DID,
		filterOwner *syntax.DID,
		filterType *syntax.NSID,
	) ([]habitat_syntax.SpaceURI, error)
	GetSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (spaces.Policy, error)
	IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
	SpaceRev(ctx context.Context, uri habitat_syntax.SpaceURI) (syntax.TID, error)
	HostedElsewhere(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)

	// Writer sets
	ListRepos(ctx context.Context, uri habitat_syntax.SpaceURI) ([]spaces.RepoInfo, error)
	ListReposSince(
		ctx context.Context, uri habitat_syntax.SpaceURI, since syntax.TID,
	) (syntax.TID, []spaces.RepoInfo, error)
	ListWritersSince(
		ctx context.Context, uri habitat_syntax.SpaceURI, since syntax.TID,
	) (syntax.TID, []spaces.RepoInfo, error)
	RemoveWriter(ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID) error
	ImportWriters(
		ctx context.Context, uri habitat_syntax.SpaceURI, writers []spaces.MetaWriter,
	) error
	RegisterRemoteWrite(
		ctx context.Context,
		uri habitat_syntax.SpaceURI,
		repo syntax.DID,
		rev syntax.TID,
		hash []byte,
	) error

	// Records
	GetRecord(
		ctx context.Context,
		uri habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey syntax.RecordKey,
	) (*spaces.Record, error)
	ListRecords(
		ctx context.Context,
		uri habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection *syntax.NSID,
	) ([]spaces.Record, error)
	DeleteRecord(
		ctx context.Context,
		uri habitat_syntax.SpaceURI,
		repo syntax.DID,
		collection syntax.NSID,
		rkey string,
	) error
	ApplyWrites(
		ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID, writes []spaces.Write,
	) ([]spaces.WriteResult, error)
	ApplyRemoteWrites(
		ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID, writes []spaces.Write,
	) ([]spaces.WriteResult, error)
	BlobReferenced(ctx context.Context, uri habitat_syntax.SpaceURI, c cid.Cid) (bool, error)

	// Repos
	RepoSnapshot(
		ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID,
	) (commit *spacecommit.Commit, blocks []spaces.RecordBlock, err error)
	RepoHeadCommit(
		ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID,
	) (*spacecommit.Commit, error)
	ListRepoOps(
		ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID, since string, limit int,
	) (ops []spaces.Record, commit *spacecommit.Commit, err error)
	ClearRepo(ctx context.Context, uri habitat_syntax.SpaceURI, repo syntax.DID) error
	ImportRepo(
		ctx context.Context,
		uri habitat_syntax.SpaceURI,
		repo syntax.DID,
		records []spaces.ImportedRecord,
	) error

	// WithTx returns the store scoped to tx, for work that joins a caller's
	// transaction, such as converting a new email-domain org to org.atgrp.
	WithTx(tx *gorm.DB) *spaces.Store
}
