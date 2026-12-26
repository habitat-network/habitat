package space

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace/manager"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// starContentType is the media type of the STAR archives the migration
	// endpoints exchange.
	starContentType = "application/vnd.dasl.star"
	// maxRepoImportBytes caps the archive importRepo reads.
	maxRepoImportBytes = 512 << 20
	// maxSpaceMetaImportBytes caps the archive importSpaceMeta reads. A space's
	// configuration and writer set are small next to its records.
	maxSpaceMetaImportBytes = 16 << 20
)

// ClearRecords implements com.atproto.space.clearRecords: it deletes every
// record the caller's repo holds in a space, including one hosted elsewhere
// (the repo is kept here, and its authority is told). Records in reserved collections
// are the space's configuration, managed through their own endpoints, and
// stay.
//
// A group session's clear is the deletes it stands for, held to the same
// rules as any delete it makes: its token, its authorizer's roles, and in
// the group's own spaces the group's write rules (so it never removes the
// last admin).
func ClearRecords(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input comatproto.ComAtprotoSpaceClearRecordsInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	caller, repo, ok := repoWriter(s, w, r, input.Repo)
	if !ok {
		return
	}
	if err := caller.RemoveFromRepo(ctx, spaceURI, repo); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if _, isSession := caller.AsGroupSession(); isSession {
		if !clearAsGroup(s, w, r, caller, spaceURI, repo) {
			return
		}
		httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceClearRecordsOutput{})
		return
	}
	err := s.SpacesStore.ClearRepo(ctx, spaceURI, repo)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("clear records: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, comatproto.ComAtprotoSpaceClearRecordsOutput{})
}

// clearAsGroup deletes every record the group's repo holds in space, but for
// reserved collections, as one batch of deletes through the write path. It
// answers failures on w.
func clearAsGroup(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
) bool {
	ctx := r.Context()
	records, err := s.SpacesStore.ListRecords(ctx, space, repo, nil)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list records to clear: %w", err))
		return false
	}
	var writes []spaces.Write
	for _, record := range records {
		if habitat_syntax.ReservedCollections.Contains(record.Collection) {
			continue
		}
		writes = append(writes, spaces.Write{
			Action:     spaces.WriteDelete,
			Collection: record.Collection,
			Rkey:       record.Rkey,
		})
	}
	if len(writes) == 0 {
		return true
	}
	_, ok := writeRecords(s, w, r, caller, space, repo, writes)
	return ok
}

// ImportRepo implements com.atproto.space.importRepo: it replaces the caller's
// repo in the archive's space with the archive's records, for account
// migration. The space must exist here already (for a space this host
// manages, restore it first with importSpaceMeta), and must let the caller
// write.
//
// A group session does not import: replacing the group's repo wholesale
// would skip the rules its records are written under.
func ImportRepo(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	archive, err := spaces.ReadRepoStar(http.MaxBytesReader(w, r.Body, maxRepoImportBytes))
	if errors.Is(err, spaces.ErrInvalidRepoArchive) {
		httpx.WriteError(ctx, w, "InvalidRepoFile", err.Error(), http.StatusBadRequest)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("read repo archive: %w", err))
		return
	}
	if archive.Commit.Repo != subject {
		httpx.WriteError(
			ctx, w, "RepoMismatch",
			"the repo does not belong to the authenticated account", http.StatusBadRequest,
		)
		return
	}
	space := archive.Commit.Space
	if _, isSession := caller.AsGroupSession(); isSession {
		httpx.WriteError(ctx, w, "NotAuthorized",
			"a group session does not import a repo: write the group's records instead",
			http.StatusForbidden)
		return
	}
	hosted, ok := hostedHere(s, w, r, space)
	if !ok {
		return
	}
	if !hosted {
		httpx.WriteError(ctx, w, "SpaceNotFound", "the space has not been imported yet",
			http.StatusBadRequest)
		return
	}
	if err := caller.WriteRepo(ctx, space, subject); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	// The archive's records are held to the rules a put of each would be.
	puts := make([]spaces.Write, len(archive.Records))
	for i, record := range archive.Records {
		puts[i] = spaces.Write{
			Action:     spaces.WritePut,
			Collection: record.Collection,
			Rkey:       record.Rkey,
			Value:      record.Value,
		}
	}
	if _, _, ok := guardWrites(s, w, r, caller, space, subject, puts); !ok {
		return
	}
	err = s.SpacesStore.ImportRepo(ctx, space, subject, archive.Records)
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteError(ctx, w, "SpaceNotFound", "the space has not been imported yet",
			http.StatusBadRequest)
	case errors.Is(err, spaces.ErrReservedCollection):
		httpx.WriteError(ctx, w, "InvalidRepoFile", err.Error(), http.StatusBadRequest)
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("import repo: %w", err))
	}
}

// ExportSpaceMeta implements com.atproto.space.exportSpaceMeta: the space's
// policy, member list and writer set as a STAR archive, for importSpaceMeta on
// the space's next host. Only the space's owner may export it.
func ExportSpaceMeta(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var params comatproto.ComAtprotoSpaceExportSpaceMetaParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, params.Space, "space uri")
	if !ok {
		return
	}
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	if err := caller.ManageSpace(ctx, spaceURI, authn.ManageExport); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	meta, err := exportSpaceMeta(s, r, spaceURI)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		httpx.WriteSpaceNotFound(ctx, w, err)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("export space meta: %w", err))
		return
	}
	archive, err := spaces.WriteSpaceMetaStar(*meta)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("serialize space meta: %w", err))
		return
	}
	w.Header().Set("Content-Type", starContentType)
	if _, err := w.Write(archive); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("write space meta: %w", err))
	}
}

func exportSpaceMeta(
	s *services.Services,
	r *http.Request,
	uri habitat_syntax.SpaceURI,
) (*spaces.SpaceMeta, error) {
	ctx := r.Context()
	policy, err := s.SpacesStore.GetSpacePolicy(ctx, uri)
	if err != nil {
		return nil, err
	}
	meta := &spaces.SpaceMeta{Space: uri, Policy: policy}
	if policy.Type == spaces.PolicyMemberSpace {
		entries, err := s.MemberManager.ListMembers(ctx, uri)
		if err != nil {
			return nil, fmt.Errorf("list members: %w", err)
		}
		// The archive's member list has no read/write split yet.
		for _, entry := range entries {
			meta.Members = append(meta.Members, entry.DID)
		}
	}
	// Removed writers are left behind: the archive carries the writer set
	// itself, so removals syncers have not seen yet are dropped with them.
	repos, err := s.SpacesStore.ListRepos(ctx, uri)
	if err != nil {
		return nil, fmt.Errorf("list writers: %w", err)
	}
	for _, repo := range repos {
		rev, err := syntax.ParseTID(repo.Rev)
		if err != nil {
			return nil, fmt.Errorf("writer %s rev: %w", repo.DID, err)
		}
		meta.Writers = append(meta.Writers, spaces.MetaWriter{
			DID: repo.DID, RepoRev: rev, Data: repo.Hash, SpaceRev: repo.SpaceRev,
		})
	}
	return meta, nil
}

// ImportSpaceMeta implements com.atproto.space.importSpaceMeta: it restores a
// space from an exportSpaceMeta archive, creating it on this host if need be
// and replacing the policy and member list it held. Writers become tracked
// repos at the archive's revisions; each writer's records arrive with its own
// importRepo.
//
// A space that does not exist here may only be created by its authority's own
// account. For one that does, the caller must own it.
func ImportSpaceMeta(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	meta, err := spaces.ReadSpaceMetaStar(
		http.MaxBytesReader(w, r.Body, maxSpaceMetaImportBytes),
	)
	switch {
	case errors.Is(err, spaces.ErrUnsupportedPolicy):
		httpx.WriteError(ctx, w, "UnsupportedPolicy", err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, spaces.ErrInvalidSpaceMeta):
		httpx.WriteError(ctx, w, "InvalidSpaceMeta", err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("read space meta: %w", err))
		return
	}
	if meta.Policy.Type == spaces.PolicyAtgrp ||
		habitat_syntax.IsAtgrpConfigurationSpaceType(meta.Space.SpaceType()) {
		writePolicyError(ctx, w, spaces.ErrUnsupportedPolicy)
		return
	}

	if err := importSpaceMeta(s, r, caller, subject, meta); err != nil {
		switch {
		case errors.Is(err, authn.ErrSessionRefused):
			// The question asked, and so err's text, says whether the space
			// exists.
			handlers.Fail(w, r, err)
		case errors.Is(err, authn.ErrDenied):
			// What was denied depends on whether the space exists here, so
			// the caller gets one answer and only the log says which it was.
			slog.WarnContext(ctx, "import space meta denied", "space", meta.Space, "err", err)
			httpx.WriteError(ctx, w, "NotAuthorized", "the caller may not import this space",
				http.StatusForbidden)
		case errors.Is(err, spaces.ErrUnsupportedPolicy):
			writePolicyError(ctx, w, err)
		default:
			httpx.WriteServerError(ctx, w, fmt.Errorf("import space meta: %w", err))
		}
	}
}

// importSpaceMeta restores meta's space as caller, whose account is subject.
// It returns an error wrapping [authn.ErrDenied] when caller may not.
func importSpaceMeta(
	s *services.Services,
	r *http.Request,
	caller authn.Caller,
	subject syntax.DID,
	meta *spaces.SpaceMeta,
) error {
	ctx := r.Context()
	uri := meta.Space
	exists, err := s.SpacesStore.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("check space: %w", err)
	}
	if exists {
		if err := caller.ManageSpace(ctx, uri, authn.ManageImport); err != nil {
			return fmt.Errorf("replace space: %w", err)
		}
	} else {
		// Only the authority's own account creates a space, so nobody claims
		// one under another account's name.
		if err := caller.ManageSpace(ctx, uri, authn.ManageCreate); err != nil {
			return fmt.Errorf("create space: %w", err)
		}
		if _, err := s.SpaceLifecycle.Create(
			ctx, uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey(), meta.Policy,
		); err != nil {
			return fmt.Errorf("create space: %w", err)
		}
		if _, err := s.Relations.SetUserRelation(
			ctx, uri, subject, habitat_syntax.AllAccess,
		); err != nil {
			return fmt.Errorf("make caller owner: %w", err)
		}
	}

	if exists {
		if err := s.SpaceLifecycle.SetPolicy(ctx, uri, meta.Policy); err != nil {
			return fmt.Errorf("set policy: %w", err)
		}
	}
	if meta.Policy.Type == spaces.PolicyMemberSpace {
		if err := replaceMembers(s, r, subject, uri, meta.Members); err != nil {
			return err
		}
	}
	if err := s.SpacesStore.ImportWriters(ctx, uri, meta.Writers); err != nil {
		return fmt.Errorf("import writers: %w", err)
	}
	return nil
}

// replaceMembers makes members the space's member list. The caller and the
// space's owner stay members regardless: removing them would lock the importer
// out of the space it is restoring.
func replaceMembers(
	s *services.Services,
	r *http.Request,
	caller syntax.DID,
	uri habitat_syntax.SpaceURI,
	members []syntax.DID,
) error {
	ctx := r.Context()
	want := make(map[syntax.DID]struct{}, len(members))
	for _, did := range members {
		want[did] = struct{}{}
		if err := s.MemberManager.AddMember(ctx, uri, did); err != nil {
			return fmt.Errorf("add member %s: %w", did, err)
		}
	}
	current, err := s.MemberManager.ListMembers(ctx, uri)
	if err != nil {
		return fmt.Errorf("list members: %w", err)
	}
	for _, entry := range current {
		did := entry.DID
		if _, keep := want[did]; keep || did == caller {
			continue
		}
		err := s.MemberManager.RemoveMember(ctx, uri, did)
		if errors.Is(err, manager.ErrCannotRemoveAuthority) {
			continue
		} else if err != nil {
			return fmt.Errorf("remove member %s: %w", did, err)
		}
	}
	return nil
}
