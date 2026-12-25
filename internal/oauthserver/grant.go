package oauthserver

import (
	"cmp"
	"net/url"
	"strings"
	"time"

	"github.com/ory/fosite"
)

// grant is what a code or refresh token stands for. It is stored instead of
// fosite's own request, whose client and session don't survive JSON.
type grant struct {
	// RequestID is the same for a code and every token that comes from it. A
	// record from before it was stored has none, nor a door or a start, and
	// readGrant gives it one.
	RequestID string `json:"request_id,omitempty"`
	ClientID  string `json:"client_id"`
	Door      Door   `json:"door,omitempty"`
	Subject   string `json:"subject"`
	// Authorizer is the personal account that authorized a group session.
	Authorizer string `json:"authorizer,omitempty"`
	// Scopes are the ones granted, which may be fewer than those requested, or
	// none. They are space-separated.
	Scopes string `json:"scopes"`
	// Audience is what the tokens are meant for, as granted.
	Audience []string `json:"audience,omitempty"`
	// Began is when the person approved the session. Nothing limits how long
	// one lasts, so it is only recorded.
	Began time.Time `json:"began,omitzero"`
	// ClientKey is the session's.
	ClientKey string    `json:"client_key,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`

	// The rest is for codes only.

	// RedirectURI is the client's, after loopbackRedirect, or "" if it sent
	// none.
	RedirectURI         string `json:"redirect_uri,omitempty"`
	CodeChallenge       string `json:"code_challenge,omitempty"`
	CodeChallengeMethod string `json:"code_challenge_method,omitempty"`
}

// usedGrant is left behind by a refresh token that was used.
type usedGrant struct {
	RequestID string    `json:"request_id"`
	ClientID  string    `json:"client_id"`
	At        time.Time `json:"at"`
}

// reuseGrace is how long after its first use a refresh token is only refused.
// An app that refreshes from two places at once isn't a thief.
const reuseGrace = time.Minute

// grantFrom is what to store for r's token of kind.
func grantFrom(r fosite.Requester, kind fosite.TokenType) grant {
	sess := sessionOf(r)
	g := grant{
		RequestID:  r.GetID(),
		ClientID:   r.GetClient().GetID(),
		Door:       sess.Door,
		Subject:    sess.Subject,
		Authorizer: sess.Authorizer,
		Scopes:     strings.Join(r.GetGrantedScopes(), " "),
		Audience:   r.GetGrantedAudience(),
		Began:      sess.Began,
		ClientKey:  sess.ClientKey,
		ExpiresAt:  sess.GetExpiresAt(kind),
	}
	if kind == fosite.AuthorizeCode {
		form := r.GetRequestForm()
		g.RedirectURI = sess.RedirectURI
		g.CodeChallenge = form.Get("code_challenge")
		g.CodeChallengeMethod = form.Get("code_challenge_method")
	}
	return g
}

// request is the request g was stored for, from client. What a record from
// before it was stored lacks is filled in, and the next record keeps it. The
// session has no expiry, since only the caller knows which kind of token g is.
func (g grant) request(client *client, mcpResource string) *fosite.Request {
	sess := newSession()
	sess.SetSubject(g.Subject)
	sess.Authorizer = g.Authorizer
	sess.Door = cmp.Or(g.Door, doorOf(client, ATProto))
	sess.Began = g.Began
	if sess.Began.IsZero() {
		sess.Began = time.Now().UTC()
	}
	sess.ClientKey = g.ClientKey
	sess.RedirectURI = g.RedirectURI

	scopes := fosite.Arguments(strings.Fields(g.Scopes))
	audience := g.Audience
	if len(audience) == 0 {
		// An MCP client that signed in before audiences were stored gains one
		// here, so it needn't sign in again.
		audience = grantedAudience(sess.Door, nil, scopes, mcpResource)
	}
	return &fosite.Request{
		ID:                g.RequestID,
		Client:            client,
		Session:           sess,
		RequestedScope:    scopes,
		GrantedScope:      scopes,
		RequestedAudience: audience,
		GrantedAudience:   audience,
		Form:              g.pkceForm(),
	}
}

// pkceForm is the part of the authorization request fosite checks a code's
// verifier against. The redirect URI isn't in it: fosite would then refuse a
// token request that leaves it out (see checkRedirectURI).
func (g grant) pkceForm() url.Values {
	form := url.Values{}
	if g.CodeChallenge != "" {
		form.Set("code_challenge", g.CodeChallenge)
	}
	if g.CodeChallengeMethod != "" {
		form.Set("code_challenge_method", g.CodeChallengeMethod)
	}
	return form
}
