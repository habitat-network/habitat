//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestE2ESeedTiny seeds the tiny test manifest into a real org on a running
// local pear, then checks who can open what. A person approves the
// authorization in a browser, as an admin of the org. See README.md.
//
//	DEMOSEED_PEAR=https://pear.local.habitat.network DEMOSEED_ORG=did:web:acme.test \
//	  go test -tags e2e ./demoseed -run TestE2ESeedTiny -v
func TestE2ESeedTiny(t *testing.T) {
	pear, org := os.Getenv("DEMOSEED_PEAR"), os.Getenv("DEMOSEED_ORG")
	if pear == "" || org == "" {
		t.Skip("set DEMOSEED_PEAR (pear's origin) and DEMOSEED_ORG (the org's handle or DID)")
	}
	ctx := t.Context()
	hc := &http.Client{Timeout: time.Minute}

	orgDID := org
	if len(org) < 4 || org[:4] != "did:" {
		var err error
		orgDID, err = (&Client{Base: pear, HTTP: hc}).ResolveHandle(ctx, org)
		require.NoError(t, err)
	}

	m, err := Load("testdata/tiny.yaml")
	require.NoError(t, err)
	desired, err := Build(m, "testdata/sources")
	require.NoError(t, err)

	token, err := Authorize(ctx, AuthConfig{
		Pear:   pear,
		OrgDID: orgDID,
		Scope:  Scope(orgDID),
		Open: func(u string) {
			t.Log("approve as an admin of the org:", u)
			fmt.Println("\nApprove as an admin of the org:\n\n  " + u + "\n")
			openBrowser(u)
		},
		Timeout: 5 * time.Minute,
		HTTP:    hc,
	})
	require.NoError(t, err)
	c := &Client{Base: pear, Token: token, HTTP: hc}

	_, err = Apply(ctx, c, orgDID, desired, os.Stdout)
	require.NoError(t, err)

	// The private channel's member list is exactly its two members (pear
	// may also list the org itself, which owns the space).
	members, err := c.ListMembers(ctx, SpaceRef{TypeChannel, "C01PRIV"}.URI(orgDID))
	require.NoError(t, err)
	var dids []string
	for _, member := range members {
		if member.DID != orgDID {
			dids = append(dids, member.DID)
		}
	}
	sort.Strings(dids)
	require.Equal(t, []string{didAva, didMaria}, dids)

	drive := SpaceRef{TypeDrive, "0ADRIVE1"}
	shared := SpaceRef{TypeSharedFile, "F2"}
	project := SpaceRef{TypeProject, "INT"}
	checks := []struct {
		why   string
		did   string
		role  Role
		space SpaceRef
		want  bool
	}{
		{"inherited from team runtime", didMaria, RoleWriter, drive, true},
		{"inherited from team sales", didNoah, RoleReader, drive, true},
		{"sales only reads the drive", didNoah, RoleWriter, drive, false},
		{"sam is on no team", didSam, RoleReader, drive, false},
		{"shared with sam directly", didSam, RoleReader, shared, true},
		{"inherited from the drive", didMaria, RoleWriter, shared, true},
		{"sales has no grant on the project", didNoah, RoleReader, project, false},
	}
	for _, check := range checks {
		allowed, err := c.CheckUserRelation(
			ctx,
			check.space.URI(orgDID),
			check.did,
			string(check.role),
		)
		require.NoError(t, err)
		require.Equal(t, check.want, allowed,
			"%s as %s of %s (%s)", check.did, check.role, check.space, check.why)
	}

	// A second run finds everything in place.
	sum, err := Apply(ctx, c, orgDID, desired, os.Stdout)
	require.NoError(t, err)
	require.Equal(t, 0, sum.Writes(), "%+v", sum)
	require.Equal(t, len(desired.Spaces), sum.SpacesExisting)
}
