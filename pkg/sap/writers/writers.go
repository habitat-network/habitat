// Package writers lists a space's writer set through
// com.atproto.space.listWriters: every repo in the space with its latest
// state, either its current revision or its removal from the writer set.
package writers

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	// TypeRepoWrite is the $type of a writer's current revision.
	TypeRepoWrite = "com.atproto.space.defs#repoWrite"
	// TypeRepoRemoved is the $type of a repo removed from the writer set.
	TypeRepoRemoved = "com.atproto.space.defs#repoRemoved"
)

// pageLimit is how many writers a listWriters page asks for, the lexicon's
// maximum.
const pageLimit = 1000

// Update is a com.atproto.space.defs#repoWrite or #repoRemoved: the shape
// listWriters lists and notifySpaceUpdate delivers.
type Update struct {
	Type         string       `json:"$type"`
	Repo         string       `json:"repo"`
	RepoRev      string       `json:"repoRev"`
	Data         atdata.Bytes `json:"data"`
	SpaceRev     string       `json:"spaceRev"`
	PrevSpaceRev string       `json:"prevSpaceRev"`
}

// Removed reports whether u is a #repoRemoved.
func (u Update) Removed() bool {
	return u.Type == TypeRepoRemoved
}

// List pages through the writers updated after since (every writer when
// empty) and returns them with the space revision the listing reached, which
// is the cursor to list from next time. The revision is empty from a host
// that reports none.
func List(
	ctx context.Context,
	client *atclient.APIClient,
	space habitat_syntax.SpaceURI,
	since syntax.TID,
) ([]Update, syntax.TID, error) {
	var all []Update
	cursor := since
	for {
		params := map[string]any{"space": space.String(), "limit": pageLimit}
		if cursor != "" {
			params["cursor"] = cursor.String()
		}
		var out struct {
			Repos  []json.RawMessage `json:"repos"`
			Cursor string            `json:"cursor"`
		}
		if err := client.Get(ctx, "com.atproto.space.listWriters", params, &out); err != nil {
			return nil, "", fmt.Errorf("list writers: %w", err)
		}
		for _, raw := range out.Repos {
			var u Update
			if err := json.Unmarshal(raw, &u); err != nil {
				return nil, "", fmt.Errorf("decode writer: %w", err)
			}
			if u.Type != TypeRepoWrite && u.Type != TypeRepoRemoved {
				continue // a variant this client doesn't know
			}
			all = append(all, u)
		}
		// A short page is the last. A full one may not be, and the next page
		// starts at the space revision it reached.
		cursor = syntax.TID(out.Cursor)
		if len(out.Repos) < pageLimit || cursor == "" {
			return all, cursor, nil
		}
	}
}
