package mcpserver

import (
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/memory"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The members of the memory access fixture's group, each with only the
// member role.
const (
	memoryAuthor   = syntax.DID("did:plc:author")
	memoryReader   = syntax.DID("did:plc:reader")
	memoryOutsider = syntax.DID("did:plc:outsider")
)

// memoryAccessFixture is a host whose group has three plain members, a
// memory service saving to the host's real stores, and an MCP server over
// them on which each member's token, named by their DID, reads every space
// of the group.
type memoryAccessFixture struct {
	scopeFixture
	memories *memory.Service
}

func setupMemoryAccess(t *testing.T) memoryAccessFixture {
	t.Helper()
	ctx := t.Context()
	h := setupHost(t)
	readGroup := "space:*?authority=" + h.group.String() + "&action=read"
	sessions := map[string]authn.MCPSession{}
	for _, did := range []syntax.DID{memoryAuthor, memoryReader, memoryOutsider} {
		_, err := h.groups.CreateMembership(ctx, h.group, did, []string{atgrp.MemberRole})
		require.NoError(t, err)
		sessions[did.String()] = scopedSession(h.access, did, h.group, readGroup)
	}
	f := scopeFixture{host: h, tokens: fakeTokens{access: h.access, sessions: sessions}}
	f.server = f.serve(t)
	return memoryAccessFixture{
		scopeFixture: f,
		memories: memory.New(
			keyval_testutil.New(t), h.groups, h.lifecycle, h.perms, h.spaces, time.Now,
		),
	}
}

// save saves content as memoryAuthor's memory in the fixture's group,
// readable by audience, and returns its record's URI.
func (f memoryAccessFixture) save(
	t *testing.T, content string, audience memory.Audience,
) habitat_syntax.SpaceRecordURI {
	t.Helper()
	id, err := f.memories.Stage(t.Context(), memory.Draft{
		Org: f.host.group, Creator: memoryAuthor, Title: "Garden", Content: content,
	})
	require.NoError(t, err)
	uri, err := f.memories.Commit(t.Context(), id, memoryAuthor, audience)
	require.NoError(t, err)
	return uri
}

// readMemory reads uri as did through get_record and the record resource,
// and returns the memory's content, or the refusal both gave.
func (f memoryAccessFixture) readMemory(
	t *testing.T, did syntax.DID, uri habitat_syntax.SpaceRecordURI,
) (string, string) {
	t.Helper()
	value, refused := f.getRecord(t, did.String(), uri)
	if refused != "" {
		return "", refused
	}
	content, ok := value["content"].(string)
	require.True(t, ok, "%s has no content: %v", uri, value)
	return content, ""
}

func TestGetRecordMemoryReadableByAudience(t *testing.T) {
	f := setupMemoryAccess(t)
	uri := f.save(t, "water the tomatoes", memory.Members{DIDs: []syntax.DID{memoryReader}})
	require.Equal(t, memory.NoteCollection, uri.Collection())
	require.Equal(t, memoryAuthor, uri.Repo())

	for _, did := range []syntax.DID{memoryAuthor, memoryReader} {
		content, refused := f.readMemory(t, did, uri)
		require.Empty(t, refused, "%s was refused", did)
		require.Equal(t, "water the tomatoes", content, did)
	}
}

func TestGetRecordMemoryOutsiderDenied(t *testing.T) {
	f := setupMemoryAccess(t)
	shared := f.save(t, "water the tomatoes", memory.Members{DIDs: []syntax.DID{memoryReader}})
	private := f.save(t, "the shed key is under the pot", memory.Private{})
	// A refused read can't be told apart from a record that doesn't exist.
	_, notFound := f.readMemory(t, memoryAuthor, habitat_syntax.ConstructSpaceRecordURI(
		shared.SpaceURI(), memoryAuthor, memory.NoteCollection, "missing",
	))
	require.NotEmpty(t, notFound)

	t.Run("a member left out of a shared memory", func(t *testing.T) {
		_, refused := f.readMemory(t, memoryOutsider, shared)
		require.Equal(t, notFound, refused)
	})

	t.Run("anyone but the author of a private memory", func(t *testing.T) {
		content, refused := f.readMemory(t, memoryAuthor, private)
		require.Empty(t, refused)
		require.Equal(t, "the shed key is under the pot", content)

		for _, did := range []syntax.DID{memoryReader, memoryOutsider} {
			_, refused := f.readMemory(t, did, private)
			require.Equal(t, notFound, refused, did)
		}
	})
}

func TestGetRecordMemoryEveryone(t *testing.T) {
	f := setupMemoryAccess(t)
	uri := f.save(t, "compost goes in the left bin", memory.Everyone{})
	require.Equal(t, memory.SelfSpace(f.host.group), uri.SpaceURI())

	content, refused := f.readMemory(t, memoryOutsider, uri)
	require.Empty(t, refused)
	require.Equal(t, "compost goes in the left bin", content)
}
