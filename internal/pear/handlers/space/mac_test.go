package space_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	spacehandler "github.com/habitat-network/habitat/internal/pear/handlers/space"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
	"github.com/habitat-network/habitat/internal/spacecommit"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// macCall sends a GET to handler with params and, if wantMAC is set, an
// Accept-Signature header.
func macCall(
	t *testing.T,
	handler http.HandlerFunc,
	params url.Values,
	wantMAC string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/?"+params.Encode(), http.NoBody)
	if wantMAC != "" {
		req.Header.Set(spacecommit.AcceptSignatureHeader, wantMAC)
	}
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

// encapsulate negotiates a shared secret against kem's public key, returning
// the Accept-Signature header to send for typ, the key share it carries, and
// the secret the response's MAC must be keyed by.
func encapsulate(t *testing.T, kem *atcrypto.PrivateKeyP256, typ string) (string, string, []byte) {
	t.Helper()
	pub, err := kem.PublicKey()
	require.NoError(t, err)
	keyShare, secret, err := spacecommit.Encapsulate(pub)
	require.NoError(t, err)
	return spacecommit.FormatMACRequest(typ, keyShare), keyShare, secret
}

func TestServer_SpaceMACs(t *testing.T) {
	ts := handlers_testutil.NewTestServer(t)
	store := ts.SpaceStore
	// A second server over the same storage that authorizes every request
	// with a space credential, the way a syncer reads.
	cred := &authntest.Verifier{}
	credTS := handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(ts.DB),
		handlers_testutil.WithFGA(ts.FGA),
		handlers_testutil.WithHive(ts.Hive),
		handlers_testutil.WithHostKey(ts.HostKey),
		handlers_testutil.WithSpaceStore(store),
		handlers_testutil.WithVerifier(authn.ValidatorMethodSpaceCredential, cred),
	)

	uri, err := store.CreateSpace(
		t.Context(),
		org,
		groupTp,
		"macs",
		spaces.Policy{Type: spaces.PolicyMemberSpace},
	)
	require.NoError(t, err)
	require.NoError(t, ts.MemberManager.AddMember(t.Context(), uri, owner))
	cred.Caller = authn.SpaceCredential{Space: uri}
	_, recordCID, err := store.PutRecord(
		t.Context(), uri, owner, groupTp, "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 1}),
	)
	require.NoError(t, err)

	// A hive-managed author's MACs are keyed by their own #atproto_kem.
	member, err := ts.Hive.MintIdentity(t.Context(), "macmember", "example.com")
	require.NoError(t, err)
	memberKEM, err := ts.Hive.KEMKeyForDID(t.Context(), member.DID)
	require.NoError(t, err)
	published, err := member.GetPublicKey(spacecommit.KEMFragment)
	require.NoError(t, err, "hive publishes the member's #atproto_kem")
	memberPub, err := memberKEM.PublicKey()
	require.NoError(t, err)
	require.True(t, memberPub.Equal(published))
	_, _, err = store.PutRecord(
		t.Context(), uri, member.DID, groupTp, "k1",
		spaces_testutil.MustMarshalRecord(t, map[string]any{"x": 2}),
	)
	require.NoError(t, err)

	repoParams := func(repo syntax.DID) url.Values {
		return url.Values{"space": {uri.String()}, "repo": {repo.String()}}
	}

	verifyCommit := func(
		t *testing.T,
		w *httptest.ResponseRecorder,
		repo syntax.DID,
		keyShare string,
		secret []byte,
		commit *comatproto.ComAtprotoSpaceDefsCommit,
	) {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, spacecommit.AcceptSignatureHeader, w.Header().Get("Vary"))
		require.NoError(t,
			spacecommit.FromXRPC(*commit).Verify(uri, repo, w.Header(), keyShare, secret))
	}

	for name, tc := range map[string]struct {
		repo syntax.DID
		kem  *atcrypto.PrivateKeyP256
	}{
		"external author, host kem key":  {owner, ts.HostKEMKey},
		"hive member, their own kem key": {member.DID, memberKEM},
	} {
		t.Run("getLatestCommit MACs the commit for "+name, func(t *testing.T) {
			header, keyShare, secret := encapsulate(t, tc.kem, spacecommit.CommitMACType)
			w := macCall(
				t,
				credTS.Handler(spacehandler.GetLatestCommit),
				repoParams(tc.repo),
				header,
			)
			var out comatproto.ComAtprotoSpaceGetLatestCommitOutput
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
			verifyCommit(t, w, tc.repo, keyShare, secret, &out.Commit)
		})
	}

	t.Run("listRepoOps MACs the head commit", func(t *testing.T) {
		header, keyShare, secret := encapsulate(t, ts.HostKEMKey, spacecommit.CommitMACType)
		w := macCall(t, credTS.Handler(spacehandler.ListRepoOps), repoParams(owner), header)
		var out comatproto.ComAtprotoSpaceListRepoOpsOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		verifyCommit(t, w, owner, keyShare, secret, &out.Commit)
	})

	// Every page carries the current commit, so every page is MACed.
	t.Run("listRepoOps MACs the commit on a page with more to come", func(t *testing.T) {
		header, keyShare, secret := encapsulate(t, ts.HostKEMKey, spacecommit.CommitMACType)
		params := repoParams(owner)
		params.Set("limit", "1")
		w := macCall(t, credTS.Handler(spacehandler.ListRepoOps), params, header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceListRepoOpsOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotEmpty(t, out.Cursor)
		verifyCommit(t, w, owner, keyShare, secret, &out.Commit)
	})

	t.Run("getRepo MACs the archive's commit", func(t *testing.T) {
		header, keyShare, secret := encapsulate(t, ts.HostKEMKey, spacecommit.CommitMACType)
		w := macCall(t, credTS.Handler(spacehandler.GetRepo), repoParams(owner), header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		rev, data, _, err := store.RepoHead(t.Context(), uri, owner)
		require.NoError(t, err)
		require.NoError(t, spacecommit.New(uri, owner, rev, data).
			Verify(uri, owner, w.Header(), keyShare, secret))
	})

	t.Run("getRecord MACs the record's URI and CID", func(t *testing.T) {
		header, keyShare, secret := encapsulate(t, ts.HostKEMKey, spacecommit.RecordMACType)
		params := repoParams(owner)
		params.Set("collection", groupTp.String())
		params.Set("rkey", "k1")
		w := macCall(t, credTS.Handler(spacehandler.GetRecord), params, header)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out comatproto.ComAtprotoSpaceGetRecordOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Equal(t, recordCID.String(), out.Cid)
		require.NoError(t, spacecommit.VerifyRecordMAC(
			w.Header(),
			habitat_syntax.ConstructSpaceRecordURI(uri, owner, groupTp, "k1").AtSpace().String(),
			cid.MustParse(out.Cid),
			keyShare,
			secret,
		))
	})

	t.Run("a space credential must request a MAC", func(t *testing.T) {
		wrongType, _, _ := encapsulate(t, ts.HostKEMKey, spacecommit.RecordMACType)
		for name, header := range map[string]string{
			"missing":    "",
			"malformed":  "not a dictionary (",
			"wrong type": wrongType,
			"bad key": `mac=("atproto-space-commit";sf);keyid="did:key:zbad";` +
				`tag="atproto-space-commit"`,
		} {
			t.Run(name, func(t *testing.T) {
				w := macCall(
					t,
					credTS.Handler(spacehandler.GetLatestCommit),
					repoParams(owner),
					header,
				)
				require.Equal(t, http.StatusBadRequest, w.Code)
				var apiErr atclient.ErrorBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &apiErr))
				require.Equal(t, "InvalidSpaceMac", apiErr.Name)
			})
		}
	})

	t.Run("an OAuth request may omit the MAC", func(t *testing.T) {
		w := macCall(t, ts.Handler(spacehandler.GetLatestCommit), repoParams(owner), "")
		require.Equal(t, http.StatusOK, w.Code)
		require.Empty(t, w.Header().Get("Atproto-Space-Commit"))
		require.Equal(t, spacecommit.AcceptSignatureHeader, w.Header().Get("Vary"))

		header, keyShare, secret := encapsulate(t, ts.HostKEMKey, spacecommit.CommitMACType)
		w = macCall(t, ts.Handler(spacehandler.GetLatestCommit), repoParams(owner), header)
		var out comatproto.ComAtprotoSpaceGetLatestCommitOutput
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		verifyCommit(t, w, owner, keyShare, secret, &out.Commit)
	})
}
