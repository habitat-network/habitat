package pearserver

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/ipfs/go-cid"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spaces"
)

func (p *PearServer) GetBlob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, q.Get("space"), "space uri")
	if !ok {
		return
	}
	caller, err := p.authn.Authenticate(
		r, authn.ValidatorMethodOAuth, authn.ValidatorMethodSpaceCredential,
	)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	if err := caller.ReadSpace(ctx, spaceURI); err != nil {
		p.fail(w, r, err)
		return
	}
	c, err := cid.Parse(q.Get("cid"))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse cid", err)
		return
	}
	referenced, err := p.spacesStore.BlobReferenced(ctx, spaceURI, c)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check blob reference: %w", err))
		return
	} else if !referenced {
		httpx.WriteError(ctx, w, "BlobNotFound", "blob not found", http.StatusNotFound)
		return
	}
	mimeType, data, err := p.blobStore.GetBlob(ctx, c)
	if errors.Is(err, spaces.ErrBlobNotFound) {
		httpx.WriteError(ctx, w, "BlobNotFound", "blob not found", http.StatusNotFound)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get blob: %w", err))
		return
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if _, err := w.Write(data); err != nil {
		slog.ErrorContext(ctx, "failed to write blob", "err", err)
		return
	}
}
