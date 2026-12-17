package handlers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	"github.com/habitat-network/habitat/internal/did"
	"github.com/habitat-network/habitat/internal/httpsig"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// invalidTokenChallenge is what indigo's oauth.ClientSession needs on a 401
// to refresh its token and retry.
const invalidTokenChallenge = `Bearer error="invalid_token"`

// oauthStub stands for the OAuth server. Like it, it takes
// requests marked Habitat-Auth-Method: oauth, knows one token, the owner's,
// and answers any other the way the OAuth server does.
type oauthStub struct{}

func (oauthStub) CanHandle(r *http.Request) bool {
	return r.Header.Get("Habitat-Auth-Method") == "oauth"
}

func (oauthStub) Authenticate(r *http.Request) (authn.Caller, error) {
	if r.Header.Get("Authorization") != "DPoP owner" {
		return nil, authn.ErrInvalidToken
	}
	return authn.Account{DID: owner}, nil
}

// TestServer_FailAnswers pins the response for every way a space read is
// refused: the status, the body and the WWW-Authenticate header.
func TestServer_FailAnswers(t *testing.T) {
	ctx := t.Context()
	// org signs credentials for its spaces, and service auth tokens.
	dir := identity.NewMockDirectory()
	orgKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	orgPub, err := orgKey.PublicKey()
	require.NoError(t, err)
	dir.Insert(*did.New(org).AtprotoKey(orgPub.Multibase()).Build())

	revocations := authn.NewCredentialRevocations(keyval_testutil.New(t).Namespace("revoked"))
	spaceCredential := authn.NewSpaceCredentialAuthMethod(dir, revocations)
	serviceAuth := authn.NewServiceAuthMethod(dir, "did:plc:host", "https://host.test")
	ts := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithVerifier(authn.ValidatorMethodOAuth, oauthStub{}),
		handlers_testutil.WithVerifier(authn.ValidatorMethodServiceAuth, serviceAuth),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, spaceCredential),
	)

	newSpace := func(skey habitat_syntax.SpaceKey) habitat_syntax.SpaceURI {
		uri, err := ts.SpaceStore.CreateSpace(
			ctx, org, groupTp, skey, spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		return uri
	}
	joined := newSpace("joined")
	require.NoError(t, ts.MemberManager.AddMember(ctx, joined, owner))
	private := newSpace("private")
	deleted := newSpace("deleted")
	require.NoError(t, ts.SpaceLifecycle.Delete(ctx, deleted))
	missing := habitat_syntax.ConstructSpaceURI(org, groupTp, "missing")

	target := func(space habitat_syntax.SpaceURI) string {
		return "/xrpc/com.atproto.space.listRecords?" + url.Values{
			"space": {space.String()}, "repo": {owner.String()},
		}.Encode()
	}
	oauth := func(token string, space habitat_syntax.SpaceURI) *http.Request {
		r := httptest.NewRequest(http.MethodGet, target(space), http.NoBody)
		r.Header.Set("Habitat-Auth-Method", "oauth")
		r.Header.Set("Authorization", "DPoP "+token)
		return r
	}
	// credential presents a credential org issued for issued, to read space
	// from the repo host audience names.
	credential := func(
		t *testing.T,
		signer atcrypto.PrivateKey,
		issued, space habitat_syntax.SpaceURI,
		audience syntax.DID,
		opts ...utils.SpaceCredentialOpt,
	) *http.Request {
		t.Helper()
		key, err := atcrypto.GeneratePrivateKeyP256()
		require.NoError(t, err)
		pub, err := key.PublicKey()
		require.NoError(t, err)
		token, err := utils.SpaceCredential(
			signer, issued, append(opts, utils.WithConfirmationKey(pub.DIDKey()))...,
		)
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodGet, target(space), http.NoBody)
		r.Header.Set("Authorization", "Atproto-Space-Credential "+token)
		r.Header.Set(httpsig.AudienceHeader, audience.String())
		require.NoError(t, httpsig.Sign(r, key, "authorization", "atproto-space-audience"))
		return r
	}
	strangerKey, err := atcrypto.GeneratePrivateKeyK256()
	require.NoError(t, err)
	require.NoError(t, revocations.Revoke(ctx, joined, []string{"revoked-jti"}))

	// answer runs r through listRecords.
	answer := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		spacehandler.ListRecords(ts.Services, w, r)
		return w
	}

	t.Run("an admitted caller reads", func(t *testing.T) {
		for name, r := range map[string]*http.Request{
			"account":          oauth("owner", joined),
			"space credential": credential(t, orgKey, joined, joined, owner),
		} {
			require.Equal(t, http.StatusOK, answer(r).Code, name)
		}
	})

	serviceToken, err := utils.ServiceAuthToken(
		orgKey, org, "did:plc:host", new(syntax.NSID("com.atproto.space.listRecords")), nil,
	)
	require.NoError(t, err)
	service := httptest.NewRequest(http.MethodGet, target(joined), http.NoBody)
	service.Header.Set("Authorization", "Bearer "+serviceToken)

	for name, tc := range map[string]struct {
		request   *http.Request
		status    int
		name      string
		message   string
		challenge string
	}{
		"no credential": {
			request: httptest.NewRequest(http.MethodGet, target(joined), http.NoBody),
			status:  http.StatusUnauthorized, name: "Unauthorized",
			message: "no supported auth method",
		},
		"a method the endpoint does not take": {
			request: service,
			status:  http.StatusUnauthorized, name: "Unauthorized",
			message: "no supported auth method",
		},
		"invalid OAuth token": {
			request: oauth("expired", joined),
			status:  http.StatusUnauthorized, name: "Unauthorized",
			challenge: invalidTokenChallenge,
		},
		"account the space does not admit": {
			request: oauth("owner", private),
			status:  http.StatusBadRequest, name: "SpaceNotFound",
		},
		"space that does not exist": {
			request: oauth("owner", missing),
			status:  http.StatusBadRequest, name: "SpaceNotFound",
		},
		"deleted space": {
			request: oauth("owner", deleted),
			status:  http.StatusBadRequest, name: "SpaceNotFound",
		},
		"credential its authority did not sign": {
			request: credential(t, strangerKey, joined, joined, owner),
			status:  http.StatusBadRequest, name: "InvalidRequest",
			message: "failed to parse token",
		},
		"credential presented to another audience": {
			request: credential(t, orgKey, joined, joined, "did:plc:elsewhere"),
			status:  http.StatusUnauthorized, name: "Unauthorized",
			message: "credential signed for another audience",
		},
		"revoked credential": {
			request: credential(t, orgKey, joined, joined, owner,
				func(claims jwt.MapClaims) { claims["jti"] = "revoked-jti" }),
			status: http.StatusUnauthorized, name: "CredentialRevoked",
			message: "space credential was revoked",
		},
		"credential for another space": {
			request: credential(t, orgKey, private, joined, owner),
			status:  http.StatusUnauthorized, name: "Unauthorized",
			message: "space credential mismatch",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := answer(tc.request)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			var body atclient.ErrorBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, atclient.ErrorBody{Name: tc.name, Message: tc.message}, body)
			require.Equal(t, tc.challenge, w.Header().Get("WWW-Authenticate"))
		})
	}
}

// TestServer_FailedLookupIsAServerError checks that a caller whose credential
// or access could not be checked is answered 500, never as refused.
func TestServer_FailedLookupIsAServerError(t *testing.T) {
	serverError := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
		var body atclient.ErrorBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "ServerError", body.Name)
	}
	listRecords := func(ts *handlers_testutil.TestServer, space habitat_syntax.SpaceURI) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		spacehandler.ListRecords(ts.Services, w, httptest.NewRequest(
			http.MethodGet,
			"/?"+url.Values{"space": {space.String()}, "repo": {owner.String()}}.Encode(),
			http.NoBody,
		))
		return w
	}

	t.Run("the credential could not be checked", func(t *testing.T) {
		ts := handlers_testutil.NewTestServer(t, handlers_testutil.WithVerifier(
			authn.ValidatorMethodOAuth,
			&authntest.Verifier{Err: errors.New("revocation store is down")},
		))
		serverError(t, listRecords(ts, habitat_syntax.ConstructSpaceURI(org, groupTp, "any")))
	})

	t.Run("the space's policy could not be read", func(t *testing.T) {
		ts := handlers_testutil.NewTestServer(t)
		space, err := ts.SpaceStore.CreateSpace(
			t.Context(), org, groupTp, "down", spaces.Policy{Type: spaces.PolicyMemberSpace},
		)
		require.NoError(t, err)
		require.NoError(t, ts.MemberManager.AddMember(t.Context(), space, owner))
		require.Equal(t, http.StatusOK, listRecords(ts, space).Code)

		db, err := ts.DB.DB()
		require.NoError(t, err)
		require.NoError(t, db.Close())
		serverError(t, listRecords(ts, space))
	})
}
