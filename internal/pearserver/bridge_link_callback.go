package pearserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/bridge"
)

// BridgeLinkCallbackPath is where a source sends a member's browser back
// once they signed in to link their account (see
// network.habitat.bridge.startAccountLink). Its absolute URL is the bridge
// host's account-link callback URL.
const BridgeLinkCallbackPath = "/bridge-link/callback"

// BridgeLinkConfirmPath is where the callback's page posts the person's
// answer: confirm the link, or cancel it.
const BridgeLinkConfirmPath = "/bridge-link/confirm"

// bridgeLinkMessageType is the type of the message the final page posts to
// the window that opened it, so the app can refresh the member's links.
const bridgeLinkMessageType = "habitat-bridge-link"

// maxConfirmForm bounds the confirm form's body: a token and an action.
const maxConfirmForm = 4 << 10

// lookupTimeout bounds resolving the member's handle for the confirm page.
const lookupTimeout = 5 * time.Second

// BridgeLinkCallback finishes a member's sign-in to a source: it asks the
// source who signed in and shows the person at the browser what would be
// linked to whom, to confirm or cancel. It links nothing itself.
//
// The flow is picked by its state alone: pear has no session at the
// callback, so the browser here may not be the member's. A member could send
// their sign-in URL to someone signed in to the source, who would land here;
// only their explicit confirmation, having been told which member the
// account goes to, links it. The page cannot be framed, so the confirmation
// cannot be clickjacked. Code, state and token are never logged.
func (p *PearServer) BridgeLinkCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	if p.bridge == nil {
		writeLinkPage(ctx, w, http.StatusBadRequest, linkUnavailable)
		return
	}
	if q.Get("error") != "" {
		// The person declined, or the source refused; the state expires. The
		// source's error code is shown as text, escaped by the template.
		writeLinkPage(ctx, w, http.StatusBadRequest,
			"The source didn't grant access ("+q.Get("error")+").")
		return
	}
	pending, err := p.bridge.CompleteAccountLink(ctx, q.Get("state"), q.Get("code"))
	if err != nil {
		status, message := linkFailure(ctx, err)
		writeLinkPage(ctx, w, status, message)
		return
	}

	account := pending.Account
	if pending.AccountName != "" && pending.AccountName != pending.Account {
		account = pending.AccountName + " (" + pending.Account + ")"
	}
	group := p.groupLabel(ctx, pending.Group)
	consequence := " will be able to read in Habitat what this " + pending.Source +
		" account can read."
	paragraphs := []string{"You signed in to " + pending.Source + " as " + account + "."}
	if handle, ok := p.handleOf(ctx, pending.Member); ok {
		member := "@" + handle.String()
		paragraphs = append(paragraphs,
			"Confirming links this "+pending.Source+" account to the Habitat member "+member+
				" in the organization "+group+". "+member+consequence,
			"Only continue if you are "+member+". If someone sent you this link, cancel.",
		)
	} else {
		// A DID names nobody a person would recognize: say so, rather than
		// ask them whether they are it.
		paragraphs = append(paragraphs,
			"Confirming links this "+pending.Source+" account to a Habitat member whose name "+
				"could not be shown ("+pending.Member.String()+") in the organization "+group+
				". That member"+consequence,
			"If you did not start this from Habitat yourself, cancel.",
		)
	}
	writeCallbackPage(ctx, w, http.StatusOK, callbackPage{
		Heading:    "Link your " + pending.Source + " account?",
		Paragraphs: paragraphs,
		Confirm:    &callbackConfirm{Action: BridgeLinkConfirmPath, Token: pending.Token},
	})
}

// BridgeLinkConfirm takes the answer to the callback's page: it writes the
// pending link, or drops it. The token is single-use and unguessable, and
// only the browser that finished the sign-in was given it, so it is itself
// the proof that this browser saw the page: the form needs no other CSRF
// token.
func (p *PearServer) BridgeLinkConfirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if p.bridge == nil {
		writeLinkPage(ctx, w, http.StatusBadRequest, linkUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConfirmForm)
	if err := r.ParseForm(); err != nil {
		writeLinkPage(ctx, w, http.StatusBadRequest, "The answer couldn't be read.")
		return
	}
	token := r.PostForm.Get("token")
	switch r.PostForm.Get("action") {
	case "confirm":
		row, err := p.bridge.ConfirmAccountLink(ctx, token)
		if err != nil {
			status, message := linkFailure(ctx, err)
			writeLinkPage(ctx, w, status, message)
			return
		}
		writeCallbackPage(ctx, w, http.StatusOK, callbackPage{
			OK:          true,
			Heading:     "Linked",
			Paragraphs:  []string{"Your " + row.Source + " account is linked."},
			MessageType: bridgeLinkMessageType,
		})
	case "cancel":
		if err := p.bridge.CancelAccountLink(ctx, token); err != nil {
			slog.ErrorContext(ctx, "cancel bridge account link", "err", err)
			writeLinkPage(ctx, w, http.StatusInternalServerError, linkTryAgain)
			return
		}
		writeCallbackPage(ctx, w, http.StatusOK, callbackPage{
			Heading:     "Cancelled",
			Paragraphs:  []string{"Nothing was linked."},
			MessageType: bridgeLinkMessageType,
		})
	default:
		writeLinkPage(ctx, w, http.StatusBadRequest, "The answer couldn't be read.")
	}
}

const (
	linkUnavailable = "This host can't link accounts."
	linkTryAgain    = "Something went wrong. Try again."
)

// writeLinkPage answers with a final page saying a link failed, and why.
func writeLinkPage(ctx context.Context, w http.ResponseWriter, status int, message string) {
	writeCallbackPage(ctx, w, status, callbackPage{
		Heading: "Couldn't link", Paragraphs: []string{message},
		MessageType: bridgeLinkMessageType,
	})
}

// linkFailure is the status and message of a page for err, from completing
// or confirming a link.
func linkFailure(ctx context.Context, err error) (int, string) {
	switch {
	case errors.Is(err, bridge.ErrLinkFlowNotFound):
		return http.StatusBadRequest,
			"This sign-in link has expired or was already used. Try linking again."
	case errors.Is(err, bridge.ErrLinkFailed):
		slog.WarnContext(ctx, "bridge account link", "err", err)
		return http.StatusBadRequest,
			"Habitat couldn't tell which account you signed in as. Try linking again."
	case errors.Is(err, bridge.ErrConnectionDisabled):
		return http.StatusBadRequest, "This connection was turned off by your organization."
	case errors.Is(err, bridge.ErrConnectionNotFound):
		return http.StatusBadRequest, "This connection was removed from your organization."
	case errors.Is(err, bridge.ErrNotMember):
		return http.StatusBadRequest,
			"The member who started this link is no longer in the organization."
	case errors.Is(err, bridge.ErrLinkingNotSupported), errors.Is(err, bridge.ErrUnknownSource):
		return http.StatusBadRequest, "This connection can't link accounts."
	default:
		slog.ErrorContext(ctx, "bridge account link", "err", err)
		return http.StatusInternalServerError, linkTryAgain
	}
}

// handleOf returns did's handle, resolving identities this host manages
// first, or false if it has none that resolves.
func (p *PearServer) handleOf(ctx context.Context, did syntax.DID) (syntax.Handle, bool) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	ident, err := p.hiveDir.LookupDID(ctx, did)
	if err != nil || ident.Handle == "" || ident.Handle == syntax.HandleInvalid {
		return "", false
	}
	return ident.Handle, true
}

// groupLabel names group for the person at the browser: its display name
// and handle, whichever it has, or its DID.
func (p *PearServer) groupLabel(ctx context.Context, group syntax.DID) string {
	name := ""
	if about, err := p.groups.About(ctx, group); err == nil {
		name = about.DisplayName
	}
	handle, ok := p.handleOf(ctx, group)
	switch {
	case name != "" && ok:
		return name + " (@" + handle.String() + ")"
	case name != "":
		return name + " (" + group.String() + ")"
	case ok:
		return "@" + handle.String()
	default:
		return group.String()
	}
}
