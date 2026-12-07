package spacecommit

import (
	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"
	lexutil "github.com/bluesky-social/indigo/lex/util"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ToXRPC shapes a Commit as the com.atproto.space.defs#commit lexicon type
// for JSON responses.
func (c Commit) ToXRPC() comatproto.SpaceDefs_Commit {
	return comatproto.SpaceDefs_Commit{
		Ver:   int64(c.Ver),
		Repo:  c.Repo.String(),
		Space: c.Space.String(),
		Rev:   c.Rev,
		Data:  lexutil.LexBytes(c.Data),
	}
}

// FromXRPC maps the lexicon JSON form of a commit (bytes fields are
// {"$bytes": "<base64>"} objects per the atproto lexicon spec, decoded by
// comatproto.SpaceDefs_Commit's own UnmarshalJSON) to its in-memory
// form. Its repo and space are taken as given; [Commit.Verify] checks them
// against the request.
func FromXRPC(c comatproto.SpaceDefs_Commit) Commit {
	return Commit{
		Ver:   int(c.Ver),
		Repo:  syntax.DID(c.Repo),
		Space: habitat_syntax.SpaceURI(c.Space),
		Rev:   c.Rev,
		Data:  c.Data,
	}
}
