package authorize

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// step is what an interaction needs before its client gets an answer.
type step int

const (
	askGroup step = iota
	askAccount
	askMember
	signInPerson
	makeGroup
	askConsent
)

// nextStep returns the first step i still needs. create is whether the request
// asks for a new group, group whether Account is one, and signedIn whether
// SignIn ended with person signed in.
func nextStep(i interaction, create, group, signedIn bool) step {
	switch {
	case create && i.Account == "" && i.NewGroup == nil:
		return askGroup
	case !create && i.Account == "":
		return askAccount
	case group && i.Actor == "":
		return askMember
	case !signedIn:
		return signInPerson
	case i.NewGroup != nil:
		return makeGroup
	default:
		return askConsent
	}
}

// next takes the browser to the next step of i, as it is stored. Everything that
// changes an interaction saves it and ends here.
func (s *Service) next(r *web.Request, i interaction) *web.Response {
	to, stop := s.stepOf(r, i)
	if stop != nil {
		return stop
	}
	return s.take(r, i, to)
}

// stepOf is nextStep for i in r's browser. A non-nil response means stop.
func (s *Service) stepOf(r *web.Request, i interaction) (step, *web.Response) {
	group, stop := s.isForGroup(r.Context(), i)
	if stop != nil {
		return 0, stop
	}
	signedIn := i.SignIn != "" && s.signin.Completed(r, i.SignIn, i.person())
	return nextStep(i, s.asksToCreate(i), group, signedIn), nil
}

// isForGroup reports whether i's Account is known and a group. A non-nil response
// means stop.
func (s *Service) isForGroup(ctx context.Context, i interaction) (bool, *web.Response) {
	if i.Account == "" {
		return false, nil
	}
	group, err := s.groups.IsGroup(ctx, i.Account)
	if err != nil {
		count := s.metrics.authorizeErr
		if i.SignIn != "" {
			count = s.metrics.callbackErr
		}
		count(ctx, err, "check_group_account")
		return false, web.Abortf(
			http.StatusInternalServerError, "failed to check group account: %w", err,
		)
	}
	return group, nil
}

// take takes the browser to a step of i.
func (s *Service) take(r *web.Request, i interaction, to step) *web.Response {
	switch to {
	case askGroup:
		return webui.SeeOther(pagePath(createGroupPath, i.ID))
	case askAccount:
		return webui.SeeOther(pagePath(accountPath, i.ID))
	case askMember:
		return webui.SeeOther(pagePath(memberPath, i.ID))
	case signInPerson:
		return s.signInPerson(r, i)
	case makeGroup:
		return s.makeGroup(r, i)
	default:
		return webui.SeeOther(pagePath(consentPath, i.ID))
	}
}

// signInPerson sends the person i names to their login provider, which brings
// them back to resumePath. If that can't start, the page that asked who signs in
// asks again.
func (s *Service) signInPerson(r *web.Request, i interaction) *web.Response {
	ctx := r.Context()
	if i.Account != "" && i.Actor != "" {
		if stop := s.requireGroupAuthorizer(ctx, i.Account, i.Actor); stop != nil {
			return stop
		}
	}
	attempt, toProvider, err := s.signin.Start(r, i.person(), pagePath(resumePath, i.ID))
	if err != nil {
		return s.signInNotStarted(ctx, i, err)
	}
	i.SignIn = attempt
	if stop := s.save(ctx, i, func(err error) {
		if i.Actor == "" {
			s.metrics.authorizeErr(ctx, err, "begin_login")
		}
	}); stop != nil {
		return stop
	}
	if i.Actor == "" {
		s.metrics.authorizeSuccess(ctx)
	}
	return toProvider
}

// signInNotStarted forgets who was to sign in, and shows the page that asked for
// them again with why it failed.
func (s *Service) signInNotStarted(
	ctx context.Context, i interaction, startErr error,
) *web.Response {
	if !errors.Is(startErr, signin.ErrOrganization) {
		// Logged since it may be the store's rather than about the handle.
		slog.WarnContext(ctx, "start sign-in", "error", startErr)
	}
	page, field := accountPath, "handle"
	switch {
	case i.Actor == "":
		s.metrics.authorizeErr(ctx, startErr, "begin_login")
		i.Account = ""
	case i.Account == "":
		page, field = createGroupPath, "creator"
		i.Actor, i.NewGroup = "", nil
	default:
		page = memberPath
		i.Actor = ""
	}
	i.SignIn = ""
	if stop := s.save(ctx, i, nil); stop != nil {
		return stop
	}
	return webui.FormError(pagePath(page, i.ID), field, signin.StartMessage(startErr))
}

// save keeps what changed in i. A non-nil response means stop. failed, if set,
// is told when the store failed, rather than the request being over.
func (s *Service) save(
	ctx context.Context, i interaction, failed func(error),
) *web.Response {
	err := s.interactions.save(ctx, i)
	if errors.Is(err, keyval.ErrNotFound) {
		return expired()
	}
	if err != nil {
		if failed != nil {
			failed(err)
		}
		return web.Abortf(http.StatusInternalServerError, "failed to save request: %w", err)
	}
	return nil
}

// pollInterval is how often poll looks.
const pollInterval = 200 * time.Millisecond

// poll calls done until it reports true, for at most limit or until ctx ends,
// and reports whether it did.
func poll(ctx context.Context, limit time.Duration, done func() bool) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for !done() {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return true
}
