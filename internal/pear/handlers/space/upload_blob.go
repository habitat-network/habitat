package space

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/atdata"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spaces"
)

func UploadBlob(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Service auth too: a member whose account is on another PDS uploads
	// through it (Atproto-Proxy), as they do their record writes.
	caller, err := s.Authenticator.Authenticate(
		r, authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth,
	)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	// A blob belongs to no space until a record references it, so any
	// caller that acts as an account may upload one.
	if _, ok := caller.Subject(); !ok {
		handlers.Fail(w, r, authn.ErrNoCredential)
		return
	}
	if err := notInstalled(ctx, s, caller); err != nil {
		handlers.Fail(w, r, err)
		return
	}
	mimeType := r.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, spaces.MaxBlobBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httpx.WriteError(ctx, w, "BlobTooLarge", "max 5MB", http.StatusRequestEntityTooLarge)
		return
	} else if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to read request body", err)
		return
	}
	c, size, err := s.BlobStore.PutBlob(ctx, mimeType, data)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("store blob: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatRepoUploadBlobOutput{
		Cid: c.String(),
		Blob: atdata.Blob{
			Ref:      atdata.CIDLink(c),
			MimeType: mimeType,
			Size:     size,
		},
	})

}
