package authorize

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"reflect"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
)

// interaction is one authorization request on its way through a browser: what
// the client asked for, and what is known so far about who it is for.
type interaction struct {
	// ID is the request_uri of a pushed request, and random for any other.
	ID string
	// Browser is the only one that may go on with the request.
	Browser signin.BrowserID
	// Door is where the browser came in, which Request.Door may differ from.
	Door oauthserver.Door
	// Form is the request as it was validated, to replay it from.
	Form url.Values

	// Account is who the session is for, a person or a group. It is empty until
	// known.
	Account syntax.DID `json:",omitempty"` // an empty DID can't be read back
	// Actor is the member who signs in for a group, or creates one. It is empty
	// for a person.
	Actor syntax.DID `json:",omitempty"`
	// Named is who the client says is signing in, for the member and
	// create-group pages.
	Named named
	// Hint is what the account page's field starts with.
	Hint string

	// NewGroup is the group to create once Actor has signed in.
	NewGroup *newGroup
	// SignIn is the sign-in person was sent to last. Whatever changes person
	// clears it.
	SignIn signin.AttemptID
}

// newGroup is the group a prompt=create request asks for.
type newGroup struct {
	Handle, DisplayName, Description string
}

// named is someone the client named. The zero named is no one.
type named struct {
	// Display is what a page shows: a handle where one resolves, else a DID.
	Display string
	DID     syntax.DID `json:",omitempty"`
	// Fixed is set when the page may not let anyone else be chosen.
	Fixed bool
}

// person is who signs in.
func (i interaction) person() syntax.DID { return cmp.Or(i.Actor, i.Account) }

// signer is who the client says signs in for the group. A hint that names the
// group itself says nothing about that.
func (i interaction) signer() named {
	if i.Named.DID == i.Account {
		return named{}
	}
	return i.Named
}

// setAccount makes the request one for did. Nothing said about another account
// counts for it: not who signed in, nor which member does.
func (i *interaction) setAccount(did syntax.DID) {
	if did != i.Account || i.Actor != "" {
		i.Account, i.Actor, i.SignIn = did, "", ""
	}
}

// setActor makes did the member who signs in. Another member's sign-in doesn't
// count for them.
func (i *interaction) setActor(did syntax.DID) {
	if did != i.Actor {
		i.Actor, i.SignIn = did, ""
	}
}

const (
	interactionNamespace = "interactions"
	// groupNamespace holds the groups made for interactions, under their IDs. It
	// is apart from them since anyone can put any ID in a URL.
	groupNamespace = "interaction_groups"
	// interactionTTL is how long an interaction lasts from its last change.
	interactionTTL = 10 * time.Minute

	// The claims on opening a pushed request and on creating a group have
	// namespaces of their own, so that giving one up can't delete a record.
	openingClaimNamespace = "interaction_opening_claims"
	groupClaimNamespace   = "interaction_group_claims"
	openingClaimTTL       = 10 * time.Second
	groupClaimTTL         = time.Minute
)

// interactionStore keeps interactions apart from the browser's Laravel session.
// That is saved whole after each request, so two tabs would overwrite each
// other's there.
type interactionStore struct {
	kv, groups keyval.Store
	// openings are claims on opening a pushed request, creations on creating a
	// group.
	openings, creations claims
}

func newInteractionStore(kv keyval.Store) *interactionStore {
	return &interactionStore{
		kv: kv.Namespace(interactionNamespace), groups: kv.Namespace(groupNamespace),
		openings:  claims{kv.Namespace(openingClaimNamespace), openingClaimTTL},
		creations: claims{kv.Namespace(groupClaimNamespace), groupClaimTTL},
	}
}

// create keeps a new interaction. It fails with keyval.ErrAlreadyExists if there
// is one with its ID.
func (s *interactionStore) create(ctx context.Context, i interaction) error {
	return s.kv.PutIfAbsent(ctx, i.ID, i, interactionTTL)
}

// load returns the interaction id names, if it belongs to browser.
func (s *interactionStore) load(
	ctx context.Context, id string, browser signin.BrowserID,
) (interaction, bool) {
	var i interaction
	if err := s.kv.Get(ctx, id, &i); err != nil {
		// A store failure counts as missing so the request fails closed, but is
		// logged: unlike an expired one, it isn't something the person did.
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "read interaction", "error", err)
		}
		return interaction{}, false
	}
	if i.Browser != browser {
		return interaction{}, false
	}
	return i, true
}

// save replaces what is kept of i. It fails with keyval.ErrNotFound for a
// request that is over, so a late tab can't bring one back. Of two tabs saving
// at once the last one wins. It wins whole, so SignIn is always the sign-in of
// the person beside it.
func (s *interactionStore) save(ctx context.Context, i interaction) error {
	return s.kv.PutIfPresent(ctx, i.ID, i, interactionTTL)
}

// end ends i whatever another tab changed, for the one caller that goes on to
// answer the client. It fails with keyval.ErrNotFound for any other.
func (s *interactionStore) end(ctx context.Context, i interaction) error {
	return s.kv.Delete(ctx, i.ID)
}

// finish ends i, for the one caller that goes on to answer the client. It fails
// with keyval.ErrNotFound for any other, and also if i isn't what is kept any
// more: another tab may have changed who the request is for since i was checked.
func (s *interactionStore) finish(ctx context.Context, i interaction) error {
	var kept interaction
	if err := s.kv.Consume(ctx, i.ID, &kept); err != nil {
		return err
	}
	if !reflect.DeepEqual(kept, i) {
		return keyval.ErrNotFound
	}
	return nil
}

// madeGroup is the group made for an interaction.
type madeGroup struct {
	Group, Creator syntax.DID
}

// saveGroup keeps the group made for the interaction id names.
func (s *interactionStore) saveGroup(ctx context.Context, id string, made madeGroup) error {
	return s.groups.Put(ctx, id, made, interactionTTL)
}

// group returns the group made for the interaction id names. It fails with
// keyval.ErrNotFound if there is none.
func (s *interactionStore) group(ctx context.Context, id string) (madeGroup, error) {
	var made madeGroup
	err := s.groups.Get(ctx, id, &made)
	return made, err
}
