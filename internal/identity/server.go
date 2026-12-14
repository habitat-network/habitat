package identity

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authn/authnhttp"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
)

const HabitatHostHeader = "Habitat-Host"

// effectiveHost returns the Habitat-Host header value if present,
// otherwise falls back to the request's Host field.
func effectiveHost(r *http.Request) string {
	if h := r.Header.Get(HabitatHostHeader); h != "" {
		return h
	}
	return r.Host
}

// Server serves DID docs and handle --> did mappings.
// Does not serve the MintIdentity endpoint.
type Server struct {
	hive          hive.Hive
	directory     *EmailDirectory
	authn         *authn.Authenticator
	pdsForwarding *forwarding.PDSForwarding
}

// NewServer constructs the hive HTTP server. The authenticator is required to
// authenticate the caller for endpoints that mint things using the identity's
// signing key (e.g. com.atproto.server.getServiceAuth). Options configure the
// identity resolution directory, which resolves through base and, with
// WithEmailResolver, also resolves work emails.
func NewServer(
	hive hive.Hive,
	authenticator *authn.Authenticator,
	pdsForwarding *forwarding.PDSForwarding,
	domain string,
	hostKey atcrypto.PrivateKeyExportable,
	base identity.Directory,
	opts ...utils.Opt[EmailDirectory],
) (*Server, error) {
	directory := NewEmailDirectory(
		// .test handles resolve locally so the frontend can sign in with them
		// (see login.NewPassthroughProvider).
		NewTestDirectory(
			NewWrappedDirectory(hive, base), hostKey, domain,
		),
		opts...,
	)
	return &Server{
		hive:          hive,
		directory:     directory,
		authn:         authenticator,
		pdsForwarding: pdsForwarding,
	}, nil
}

// GetServiceAuth implements com.atproto.server.getServiceAuth for habitat-hosted
// identities. Habitat owns the signing key registered in the identity's did:web
// doc, so it (not the upstream PDS) is what can mint atproto-compatible service
// auth JWTs. Downstream services verify the token by resolving the DID and
// fetching the same signing key, with no changes needed on their end.
func (s *Server) GetServiceAuth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := s.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		authnhttp.WriteError(w, r, err)
		return
	}
	subject, ok := caller.Subject()
	if !ok {
		authnhttp.WriteError(w, r, authn.ErrNoCredential)
		return
	}

	aud := r.URL.Query().Get("aud")
	if aud == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required parameter: aud", nil)
		return
	}

	var ttl *time.Duration
	if expStr := r.URL.Query().Get("exp"); expStr != "" {
		expUnix, err := strconv.ParseInt(expStr, 10, 64)
		if err != nil {
			httpx.WriteInvalidRequest(ctx, w, "invalid exp", err)
			return
		}
		ttl = new(time.Until(time.Unix(expUnix, 0)))
		if *ttl <= 0 {
			httpx.WriteError(
				ctx, w, "BadExpiration", "expiration is in the past", http.StatusBadRequest,
			)
			return
		}
	}

	var lxm *syntax.NSID
	var method syntax.NSID
	if lxmStr := r.URL.Query().Get("lxm"); lxmStr != "" {
		parsed, ok := httpx.ParseNSIDInput(ctx, w, lxmStr, "lxm")
		if !ok {
			return
		}
		lxm, method = &parsed, parsed
	}
	if err := caller.MintServiceAuth(ctx, aud, method); err != nil {
		authnhttp.WriteMintError(w, r, err)
		return
	}

	privKey, err := s.hive.PrivateKeyForDID(ctx, subject)
	if errors.Is(err, identity.ErrDIDNotFound) {
		s.pdsForwarding.ServeHTTP(w, r)
		return
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("fetching signing key: %w", err))
		return
	}
	token, err := utils.ServiceAuthToken(privKey, subject, aud, lxm, ttl)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("signing service auth: %w", err))
		return
	}

	httpx.WriteJSON(ctx, w, http.StatusOK, struct {
		Token string `json:"token"`
	}{Token: token})

}

// For now, DIDs and handles are public. Eventually, we can make them private behind an
// auth boundary, to not leak info about who is in an org.

// Serve DID Doc ( satisfy /{did}/.well-known/did.json )
func (s *Server) ServeDIDDoc(w http.ResponseWriter, r *http.Request) {
	// Get the requested DID
	reqDID, err := syntax.ParseDID("did:web:" + effectiveHost(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	ident, err := s.hive.LookupDID(r.Context(), reqDID)
	// TODO: better status codes dependening on the identity.Err type
	if err != nil {
		http.NotFound(w, r)
		return
	}
	did.NewHandler(ident).ServeHTTP(w, r)
}

// Serve handle DID ( satisfy /{handle}/.well-known/atproto-did )
func (s *Server) ServeHandle(w http.ResponseWriter, r *http.Request) {
	handle, err := syntax.ParseHandle(effectiveHost(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	ident, err := s.hive.LookupHandle(r.Context(), handle)
	// TODO: better status codes dependening on the identity.Err type
	if err != nil {
		http.Error(
			w,
			"internal error",
			http.StatusInternalServerError,
		) // don't leak whether the DID exists or not
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(ident.DID.String()))
}

// ResolveDID implements com.atproto.identity.resolveDid.
func (s *Server) ResolveDID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	did, ok := httpx.ParseDIDInput(ctx, w, r.URL.Query().Get("did"), "did")
	if !ok {
		return
	}
	ident, err := s.directory.LookupDID(ctx, did)
	if errors.Is(err, identity.ErrDIDNotFound) {
		httpx.WriteError(ctx, w, "DidNotFound", "DID not found", http.StatusBadRequest)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("resolving DID: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, atproto.IdentityResolveDid_Output{
		DidDoc: ident.DIDDocument(),
	})

}

// ResolveHandle implements com.atproto.identity.resolveHandle.
func (s *Server) ResolveHandle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	handleStr := r.URL.Query().Get("handle")
	if handleStr == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required parameter: handle", nil)
		return
	}
	// resolveHandle takes a handle; a DID reads as an invalid handle.
	if _, err := syntax.ParseDID(handleStr); err == nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid handle", nil)
		return
	}
	ident, err := s.directory.LookupIdentifier(ctx, handleStr)
	if errors.Is(err, identity.ErrDIDNotFound) {
		// an email without an identity reads as an unknown handle
		err = identity.ErrHandleNotFound
	}
	if errors.Is(err, identity.ErrHandleNotFound) {
		httpx.WriteError(ctx, w, "HandleNotFound", "handle not found", http.StatusBadRequest)
		return
	}
	if errors.Is(err, identity.ErrInvalidHandle) {
		httpx.WriteInvalidRequest(ctx, w, "invalid handle", err)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("resolving handle: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, atproto.IdentityResolveHandle_Output{
		Did: ident.DID.String(),
	})

}

// ResolveIdentity implements com.atproto.identity.resolveIdentity.
func (s *Server) ResolveIdentity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identifier := r.URL.Query().Get("identifier")
	if identifier == "" {
		httpx.WriteInvalidRequest(ctx, w, "missing required parameter: identifier", nil)
		return
	}
	ident, err := s.directory.LookupIdentifier(ctx, identifier)
	if errors.Is(err, emaildomain.ErrNotProvisioned) {
		// Told apart so a client can start this person's first sign-in, by
		// sending them to pear with the email as the login hint.
		httpx.WriteError(
			ctx, w, "EmailNotProvisioned", "email has no identity until it signs in",
			http.StatusBadRequest,
		)
		return
	}
	if errors.Is(err, identity.ErrDIDNotFound) {
		httpx.WriteError(ctx, w, "DidNotFound", "DID not found", http.StatusBadRequest)
		return
	}
	if errors.Is(err, identity.ErrHandleNotFound) {
		httpx.WriteError(ctx, w, "HandleNotFound", "handle not found", http.StatusBadRequest)
		return
	}
	if errors.Is(err, identity.ErrInvalidHandle) {
		httpx.WriteInvalidRequest(ctx, w, "invalid identifier", err)
		return
	}
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("resolving identity: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, atproto.IdentityDefs_IdentityInfo{
		Did:    ident.DID.String(),
		Handle: ident.Handle.String(),
		DidDoc: ident.DIDDocument(),
	})

}
