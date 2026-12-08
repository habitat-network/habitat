package httpx

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/atclient"
)

// WriteJSON writes v as a JSON body with the given status. It sets the
// content type before WriteHeader, which freezes the headers, and respects one
// the caller already set: DID documents are served as application/did+ld+json.
func WriteJSON(ctx context.Context, w http.ResponseWriter, status int, v any) {
	bytes, err := json.Marshal(v)
	if err != nil {
		slog.ErrorContext(ctx, "marshal json", "err", err)
		WriteError(ctx, w, "marshal json", err.Error(), http.StatusInternalServerError)
		return
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_, err = w.Write(bytes)
	if err != nil {
		slog.ErrorContext(ctx, "write json", "err", err)
	}
}

// WriteError writes an XRPC error body with the given status. A lexicon's
// *NotFound errors (RecordNotFound, SpaceNotFound, ...) are 400s: 404 is
// reserved for an XRPC method this host doesn't serve.
// An error body is always JSON, even over a content type a handler set for
// its success response.
func WriteError(ctx context.Context, w http.ResponseWriter, name string, msg string, code int) {
	w.Header().Del("Content-Type")
	WriteJSON(ctx, w, code, atclient.ErrorBody{Name: name, Message: msg})
}

func WriteInvalidRequest(ctx context.Context, w http.ResponseWriter, msg string, err error) {
	slog.WarnContext(ctx, "bad request", "msg", msg, "err", err)
	WriteError(ctx, w, "InvalidRequest", msg, http.StatusBadRequest)
}

func WriteSpaceNotFound(ctx context.Context, w http.ResponseWriter, err error) {
	slog.WarnContext(ctx, "space not found", "err", err)
	WriteError(ctx, w, "SpaceNotFound", "" /* msg */, http.StatusBadRequest)
}

func WriteRepoNotFound(ctx context.Context, w http.ResponseWriter, err error) {
	slog.WarnContext(ctx, "repo not found", "err", err)
	WriteError(ctx, w, "RepoNotFound", "" /* msg */, http.StatusBadRequest)
}

func WriteRecordNotFound(ctx context.Context, w http.ResponseWriter, err error) {
	slog.WarnContext(ctx, "record not found", "err", err)
	WriteError(ctx, w, "RecordNotFound", "" /* msg */, http.StatusBadRequest)
}

func WriteRecordAlreadyExists(ctx context.Context, w http.ResponseWriter, err error) {
	slog.WarnContext(ctx, "record already exists", "err", err)
	WriteError(ctx, w, "RecordAlreadyExists", "" /* msg */, http.StatusConflict)
}

func WriteNotSupported(ctx context.Context, w http.ResponseWriter, msg string) {
	slog.ErrorContext(ctx, "not supported", "msg", msg)
	WriteError(ctx, w, "NotSupported", msg, http.StatusNotImplemented)
}

func WriteServerError(ctx context.Context, w http.ResponseWriter, err error) {
	slog.ErrorContext(ctx, "server error", "err", err)
	WriteError(
		ctx, w, "ServerError",
		err.Error(), // probably fine to leak debug details for unexpected errors
		http.StatusInternalServerError,
	)
}

func WriteInvalidClientAttestation(
	ctx context.Context,
	w http.ResponseWriter,
	msg string,
	err error,
) {
	slog.WarnContext(ctx, "invalid client attestation", "err", err)
	WriteError(ctx, w, "InvalidClientAttestation", msg, http.StatusBadRequest)
}

func WriteUnauthorized(ctx context.Context, w http.ResponseWriter, msg string, err error) {
	slog.WarnContext(ctx, "unauthorized", "msg", msg, "err", err)
	WriteError(ctx, w, "Unauthorized", msg, http.StatusUnauthorized)
}
