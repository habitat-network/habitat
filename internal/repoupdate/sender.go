// Package repoupdate tells the authority of a space that a repo this host
// keeps in it has changed. When the authority is another host, it learns of
// each write from the repo's host with com.atproto.space.notifyRepoUpdate. The
// spaces store queues those notifications with the writes; the [Sender] here
// delivers them, retrying as the queue directs.
package repoupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spaces"
	"github.com/habitat-network/habitat/internal/utils"
)

const (
	method syntax.NSID = "com.atproto.space.notifyRepoUpdate"
	// pollInterval is how often Run looks for due updates.
	pollInterval = 10 * time.Second
	// pageSize bounds how many updates are sent at once.
	pageSize = 20
	// attemptTimeout bounds one delivery, and so stays under the queue's lease.
	attemptTimeout = 10 * time.Second
	// tokenTTL is how long a service-auth token lives; it is minted per attempt.
	tokenTTL = 30 * time.Second
	// maxResponse bounds the response body read from an authority.
	maxResponse = 8 << 10
)

// Store is the part of [spaces.Store] the [Sender] drains.
type Store interface {
	ClaimRepoUpdates(ctx context.Context, now time.Time, limit int) ([]spaces.RepoUpdate, error)
	CompleteRepoUpdate(
		ctx context.Context,
		update spaces.RepoUpdate,
		now time.Time,
		outcome spaces.UpdateOutcome,
	) (bool, error)
}

// Keys resolves the signing key of an account hosted here. hive.Hive satisfies
// it, returning [identity.ErrDIDNotFound] for any other account.
type Keys interface {
	PrivateKeyForDID(ctx context.Context, did syntax.DID) (atcrypto.PrivateKey, error)
}

// Sender delivers queued repo updates to the authorities of their spaces.
type Sender struct {
	store Store
	dir   identity.Directory
	keys  Keys
	httpc *http.Client
	now   func() time.Time
}

// Option customizes a [Sender].
type Option func(*Sender)

// WithClock sets the Sender's clock, which dates its claims and completions.
func WithClock(now func() time.Time) Option {
	return func(s *Sender) { s.now = now }
}

// New creates a Sender. dir resolves a space authority to its PDS, which is
// its space host, and httpc makes the calls: it should refuse non-public
// addresses, as [httpx.NewPublicClient] does, since an authority's endpoint
// comes from its DID document.
func New(
	store Store,
	dir identity.Directory,
	keys Keys,
	httpc *http.Client,
	opts ...Option,
) *Sender {
	s := &Sender{store: store, dir: dir, keys: keys, httpc: httpc, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	// An authority's host must answer the call itself.
	client := *s.httpc
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	s.httpc = &client
	return s
}

// Run sends due updates until ctx is done. Running it in several processes at
// once is safe: each update is claimed before it is attempted.
func (s *Sender) Run(ctx context.Context) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if err := s.SendDue(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "repoupdate: send due updates", "err", err)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
	}
}

// SendDue claims every update that is due, a page at a time, and attempts
// each. An update that can't be sent is left for the queue to retry or drop.
func (s *Sender) SendDue(ctx context.Context) error {
	for ctx.Err() == nil {
		due, err := s.store.ClaimRepoUpdates(ctx, s.now(), pageSize)
		if err != nil {
			return err
		}
		var wg sync.WaitGroup
		for _, update := range due {
			wg.Go(func() { s.attempt(ctx, update) })
		}
		wg.Wait()
		if len(due) < pageSize {
			return nil
		}
	}
	return context.Cause(ctx)
}

func (s *Sender) attempt(ctx context.Context, update spaces.RepoUpdate) {
	outcome, err := s.send(ctx, update)
	log := slog.With("space", update.Space, "repo", update.Repo, "rev", update.Rev)
	switch {
	case err == nil:
	case outcome == spaces.UpdateRetry:
		log.WarnContext(ctx, "repoupdate: notifyRepoUpdate will be retried", "err", err)
	default:
		log.WarnContext(ctx, "repoupdate: notifyRepoUpdate dropped", "err", err)
	}
	if _, err := s.store.CompleteRepoUpdate(ctx, update, s.now(), outcome); err != nil {
		log.ErrorContext(ctx, "repoupdate: settle notifyRepoUpdate", "err", err)
	}
}

// send makes one delivery attempt. The error says why an attempt that didn't
// deliver didn't, and the outcome whether another attempt could.
func (s *Sender) send(ctx context.Context, update spaces.RepoUpdate) (spaces.UpdateOutcome, error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()

	// Only a repo hosted here can be signed for.
	key, err := s.keys.PrivateKeyForDID(ctx, update.Repo)
	if errors.Is(err, identity.ErrDIDNotFound) {
		return spaces.UpdatePermanentFailure, fmt.Errorf("no key for %s: %w", update.Repo, err)
	} else if err != nil {
		return spaces.UpdateRetry, fmt.Errorf("key for %s: %w", update.Repo, err)
	}

	authority := update.Space.SpaceAuthority()
	ident, err := s.dir.LookupDID(ctx, authority)
	if errors.Is(err, identity.ErrDIDNotFound) {
		return spaces.UpdatePermanentFailure, fmt.Errorf("resolve %s: %w", authority, err)
	} else if err != nil {
		return spaces.UpdateRetry, fmt.Errorf("resolve %s: %w", authority, err)
	}
	endpoint, err := url.Parse(ident.PDSEndpoint())
	if err != nil || endpoint.Host == "" {
		return spaces.UpdatePermanentFailure, fmt.Errorf("%s has no usable PDS", authority)
	}

	body, err := json.Marshal(comatproto.ComAtprotoSpaceNotifyRepoUpdateInput{
		Space:   update.Space.AtSpace().String(),
		Repo:    update.Repo.String(),
		RepoRev: update.Rev.String(),
		Data:    atdata.Bytes(update.Data),
	})
	if err != nil {
		return spaces.UpdatePermanentFailure, err
	}
	token, err := utils.ServiceAuthToken(
		key, update.Repo, authority.String()+"#atproto_pds", new(method), new(tokenTTL),
	)
	if err != nil {
		return spaces.UpdatePermanentFailure, fmt.Errorf("sign service auth: %w", err)
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, endpoint.JoinPath("xrpc", method.String()).String(),
		bytes.NewReader(body),
	)
	if err != nil {
		return spaces.UpdatePermanentFailure, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.httpc.Do(req)
	if errors.Is(err, httpx.ErrNonPublicAddress) {
		return spaces.UpdatePermanentFailure, err
	} else if err != nil {
		// The authority may have taken the update before the response was lost,
		// and a repeat is harmless: it ignores a revision it already has.
		return spaces.UpdateRetry, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	var xrpcErr struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(respBody, &xrpcErr)
	return outcomeOf(resp.StatusCode, xrpcErr.Error)
}

// errSpaceNotFound is the XRPC error an authority answers for a space it
// doesn't have.
const errSpaceNotFound = "SpaceNotFound"

// outcomeOf classifies the authority's HTTP status and XRPC error name:
// transient ones are tried again, and any other refusal is final, since
// sending the same update again can't change it. A space the authority
// doesn't have yet is transient too: an org.atgrp inbox is created when its
// member first signs in, which can be after a group writes an invite into it.
func outcomeOf(status int, xrpcError string) (spaces.UpdateOutcome, error) {
	switch {
	case status >= 200 && status < 300:
		return spaces.UpdateDelivered, nil
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests,
		status >= 500:
		return spaces.UpdateRetry, fmt.Errorf("authority answered %d", status)
	case status == http.StatusBadRequest && xrpcError == errSpaceNotFound:
		return spaces.UpdateRetry, fmt.Errorf("authority has no such space yet")
	default:
		return spaces.UpdatePermanentFailure, fmt.Errorf("authority answered %d", status)
	}
}
