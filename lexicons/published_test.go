package lexicons

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/api/agnostic"
	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
)

// TestHabitatPermissionsPublished checks that every lexicon in
// HabitatPermissions matches the schema record published for its NSID.
//
// A PDS expands `include:network.habitat.authMember` (and checks space
// types) from the published record, not from this repo, so a method added
// to a permission set here does nothing for sign-ins until the record is
// republished: the session lacks it and the PDS answers "Missing required
// scope". Publish with `goat lex publish --update` from the lexicon
// authority's account.
//
// It reads the records from habitatLexiconAuthority's repo rather than
// resolving each NSID's _lexicon DNS record. It reads the live network, so it only runs with
// HABITAT_CHECK_PUBLISHED_LEXICONS=1 (the lexicons workflow sets it).
// habitatLexiconAuthority is the account that publishes network.habitat.*
// lexicons, which _lexicon.habitat.network and _lexicon.docs.habitat.network
// point to.
const habitatLexiconAuthority = syntax.DID("did:plc:v3amhno5wvyfams6aioqqj66")

func TestHabitatPermissionsPublished(t *testing.T) {
	if os.Getenv("HABITAT_CHECK_PUBLISHED_LEXICONS") != "1" {
		t.Skip("set HABITAT_CHECK_PUBLISHED_LEXICONS=1 to compare with the published lexicons")
	}
	ctx := context.Background()
	authority, err := identity.DefaultDirectory().LookupDID(ctx, habitatLexiconAuthority)
	require.NoError(t, err)
	client := atclient.NewAPIClient(authority.PDSEndpoint())
	err = fs.WalkDir(HabitatPermissions, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(HabitatPermissions, path)
		if err != nil {
			return err
		}
		var local map[string]any
		if err := json.Unmarshal(raw, &local); err != nil {
			return err
		}
		var head struct {
			ID syntax.NSID `json:"id"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return err
		}
		id := head.ID
		t.Run(id.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			res, err := agnostic.RepoGetRecord(ctx, client, "", "com.atproto.lexicon.schema", habitatLexiconAuthority.String(), id.String())
			require.NoError(t, err, "%s (lexicons/%s) isn't published", id, path)
			require.NotNil(t, res.Value)
			var remote map[string]any
			require.NoError(t, json.Unmarshal(*res.Value, &remote))
			delete(remote, "$type")
			require.Equal(t, local, remote, "published %s differs from lexicons/%s; republish it", id, path)
		})
		return nil
	})
	require.NoError(t, err)
}
