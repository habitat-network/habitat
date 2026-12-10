// Package sharehttp serves the JSON endpoints behind pear's memory share page,
// where the creator of a staged memory chooses who can read it. Every
// endpoint answers only the browser's pear session for the draft's creator.
package sharehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/memory"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/usersession"
)

const (
	// Path reads a stage (GET ?id=) and commits it (POST).
	Path = "/ui-api/memory/share"
	// CancelPath discards a stage (POST).
	CancelPath = "/ui-api/memory/share/cancel"

	// maxBodyBytes caps a POST body.
	maxBodyBytes = 4096
)

// Sessions reads the browser's pear session ([*usersession.Manager]).
type Sessions interface {
	Read(
		ctx context.Context,
		w http.ResponseWriter,
		r *http.Request,
	) (usersession.Session, bool, error)
}

// Roster lists an org's members ([*atgrp.Store]).
type Roster interface {
	ListMembers(ctx context.Context, group syntax.DID) ([]syntax.DID, error)
}

// Profiles describes people, one view per DID in order
// ([*pearserver.PearServer]).
type Profiles interface {
	ProfileViews(
		ctx context.Context, dids []syntax.DID,
	) []habitat.NetworkHabitatActorGetProfilesProfileView
}

// Memories reads, commits and discards staged memories ([*memory.Service]).
type Memories interface {
	Commit(
		ctx context.Context, id memory.StageID, actor syntax.DID, a memory.Audience,
	) (habitat_syntax.SpaceRecordURI, error)
	Status(ctx context.Context, id memory.StageID, actor syntax.DID) (memory.Status, error)
	Discard(ctx context.Context, id memory.StageID, actor syntax.DID) error
}

// audienceKind is the wire name of a memory.Audience.
type audienceKind string

const (
	kindEveryone audienceKind = "everyone"
	kindPrivate  audienceKind = "private"
	kindMembers  audienceKind = "members"
)

// stageState is the wire name of a memory.State.
type stageState string

const (
	statePending   stageState = "pending"
	stateCommitted stageState = "committed"
)

type draftView struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

type orgView struct {
	DID  string `json:"did"`
	Name string `json:"name"`
}

type memberView struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
}

// getResponse is HandleGet's body. A pending stage carries its draft and the
// org's other members; a committed one only its URI.
type getResponse struct {
	Status  stageState   `json:"status"`
	URI     string       `json:"uri,omitempty"`
	Draft   *draftView   `json:"draft,omitempty"`
	Org     orgView      `json:"org"`
	Members []memberView `json:"members,omitzero"`
}

type audienceRequest struct {
	Kind    audienceKind `json:"kind"`
	Members []string     `json:"members"`
}

type commitRequest struct {
	ID       memory.StageID  `json:"id"`
	Audience audienceRequest `json:"audience"`
}

type commitResponse struct {
	URI string `json:"uri"`
}

type cancelRequest struct {
	ID memory.StageID `json:"id"`
}

var errBadAudience = errors.New("invalid audience")

// Handler serves the share page's endpoints.
type Handler struct {
	memories    Memories
	sessions    Sessions
	roster      Roster
	profiles    Profiles
	dir         identity.Directory
	origin      string
	crossOrigin *http.CrossOriginProtection
}

// New returns a Handler for memories m, answering the sessions of pear's own
// pages at origin ("https://" + domain). It lists a draft's org members with
// roster and profiles, and names the org with dir.
func New(
	m Memories,
	sessions Sessions,
	roster Roster,
	profiles Profiles,
	dir identity.Directory,
	origin string,
) (*Handler, error) {
	crossOrigin := http.NewCrossOriginProtection()
	if err := crossOrigin.AddTrustedOrigin(origin); err != nil {
		return nil, fmt.Errorf("trust share page origin: %w", err)
	}
	return &Handler{
		memories:    m,
		sessions:    sessions,
		roster:      roster,
		profiles:    profiles,
		dir:         dir,
		origin:      origin,
		crossOrigin: crossOrigin,
	}, nil
}

// HandleGet answers GET ?id= with the stage, for its creator.
func (h *Handler) HandleGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	// A GET passes the cross-origin check, but its answer holds the draft.
	if origin := r.Header.Get("Origin"); origin != "" && origin != h.origin {
		writeForbidden(ctx, w, "cross-origin request")
		return
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return
	}
	id := memory.StageID(r.URL.Query().Get("id"))
	if id == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing id", nil)
		return
	}
	status, err := h.memories.Status(ctx, id, actor)
	if err != nil {
		writeMemoryError(ctx, w, err)
		return
	}
	org := status.Draft.Org
	resp := getResponse{Org: orgView{DID: org.String(), Name: h.orgName(ctx, org)}}
	switch status.State {
	case memory.StateCommitted:
		resp.Status = stateCommitted
		resp.URI = string(status.URI)
	case memory.StatePending:
		resp.Status = statePending
		resp.Draft = &draftView{Title: status.Draft.Title, Content: status.Draft.Content}
		resp.Members, err = h.members(ctx, org, status.Draft.Creator)
		if err != nil {
			httpx.WriteServerError(ctx, w, err)
			return
		}
	default:
		httpx.WriteServerError(ctx, w, fmt.Errorf("unknown memory state %d", status.State))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, resp)
}

// HandleCommit takes POST {"id", "audience": {"kind", "members"?}}, saves the
// stage for its creator and answers {"uri"}.
func (h *Handler) HandleCommit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req commitRequest
	actor, ok := h.readPost(w, r, &req)
	if !ok {
		return
	}
	audience, err := parseAudience(req.Audience)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
		return
	}
	uri, err := h.memories.Commit(ctx, req.ID, actor, audience)
	if err != nil {
		writeMemoryError(ctx, w, err)
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, commitResponse{URI: string(uri)})
}

// HandleCancel takes POST {"id"} and discards the stage for its creator.
func (h *Handler) HandleCancel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req cancelRequest
	actor, ok := h.readPost(w, r, &req)
	if !ok {
		return
	}
	if err := h.memories.Discard(ctx, req.ID, actor); err != nil {
		writeMemoryError(ctx, w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// readPost checks a POST came from pear's own pages as JSON from a signed-in
// browser, and decodes its body, which must name a stage, into req. It returns
// the session's DID, or writes the error and false.
func (h *Handler) readPost(
	w http.ResponseWriter, r *http.Request, req interface{ stageID() memory.StageID },
) (syntax.DID, bool) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if err := h.crossOrigin.Check(r); err != nil {
		writeForbidden(ctx, w, "cross-origin request")
		return "", false
	}
	if mediaType, _, err := mime.ParseMediaType(
		r.Header.Get("Content-Type"),
	); err != nil || mediaType != "application/json" {
		httpx.WriteError(
			ctx, w, "InvalidRequest", "expected application/json",
			http.StatusUnsupportedMediaType,
		)
		return "", false
	}
	actor, ok := h.actor(w, r)
	if !ok {
		return "", false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).
		Decode(req); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid request body", err)
		return "", false
	}
	if req.stageID() == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing id", nil)
		return "", false
	}
	return actor, true
}

func (r *commitRequest) stageID() memory.StageID { return r.ID }
func (r *cancelRequest) stageID() memory.StageID { return r.ID }

// actor returns the DID of the request's pear session, or writes 401 (or 500)
// and false.
func (h *Handler) actor(w http.ResponseWriter, r *http.Request) (syntax.DID, bool) {
	ctx := r.Context()
	session, ok, err := h.sessions.Read(ctx, w, r)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to read session: %w", err))
		return "", false
	}
	if !ok {
		httpx.WriteUnauthorized(ctx, w, "not signed in", nil)
		return "", false
	}
	return session.DID, true
}

// members describes org's members but creator.
func (h *Handler) members(
	ctx context.Context, org, creator syntax.DID,
) ([]memberView, error) {
	dids, err := h.roster.ListMembers(ctx, org)
	if err != nil {
		return nil, fmt.Errorf("list org members: %w", err)
	}
	dids = slices.DeleteFunc(slices.Clone(dids), func(d syntax.DID) bool { return d == creator })
	members := make([]memberView, 0, len(dids))
	for _, p := range h.profiles.ProfileViews(ctx, dids) {
		members = append(members, memberView{
			DID:         p.Did,
			Handle:      p.Handle,
			DisplayName: p.DisplayName,
			Avatar:      p.AvatarUrl,
		})
	}
	return members, nil
}

// orgName names org: its handle, or its DID when it has none.
func (h *Handler) orgName(ctx context.Context, org syntax.DID) string {
	ident, err := h.dir.LookupDID(ctx, org)
	if err != nil || ident.Handle.IsInvalidHandle() {
		return org.String()
	}
	return ident.Handle.String()
}

// parseAudience returns the memory.Audience a names. Members may only be
// listed for the members kind.
func parseAudience(a audienceRequest) (memory.Audience, error) {
	if a.Kind != kindMembers && a.Members != nil {
		return nil, fmt.Errorf("%w: members are only for %q", errBadAudience, kindMembers)
	}
	switch a.Kind {
	case kindEveryone:
		return memory.Everyone{}, nil
	case kindPrivate:
		return memory.Private{}, nil
	case kindMembers:
		dids := make([]syntax.DID, 0, len(a.Members))
		for _, m := range a.Members {
			did, err := syntax.ParseDID(m)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errBadAudience, err)
			}
			dids = append(dids, did)
		}
		return memory.Members{DIDs: dids}, nil
	default:
		return nil, fmt.Errorf("%w: unknown kind %q", errBadAudience, a.Kind)
	}
}

// writeMemoryError writes the response for err from Memories. Its bodies
// never carry draft fields.
func writeMemoryError(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memory.ErrNotFound):
		httpx.WriteError(
			ctx, w, "NotFound", "this memory has expired or was not found", http.StatusNotFound,
		)
	case errors.Is(err, memory.ErrNotCreator):
		writeForbidden(ctx, w, "this memory belongs to someone else")
	case errors.Is(err, memory.ErrNotMember):
		httpx.WriteInvalidRequest(ctx, w, "everyone chosen must be a member of the org", err)
	case errors.Is(err, memory.ErrNoMembers):
		httpx.WriteInvalidRequest(ctx, w, "choose at least one person", err)
	case errors.Is(err, memory.ErrTooManyMembers):
		httpx.WriteInvalidRequest(
			ctx, w, fmt.Sprintf("choose at most %d people", memory.MaxMembers), err,
		)
	case errors.Is(err, memory.ErrCommitInProgress):
		httpx.WriteError(
			ctx, w, "Conflict", "this memory is already being saved", http.StatusConflict,
		)
	default:
		httpx.WriteServerError(ctx, w, err)
	}
}

func writeForbidden(ctx context.Context, w http.ResponseWriter, msg string) {
	httpx.WriteError(ctx, w, "Forbidden", msg, http.StatusForbidden)
}
