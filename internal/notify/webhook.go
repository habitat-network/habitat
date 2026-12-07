package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Methods of the notification endpoint a syncer registers through
// com.atproto.space.authorizeSpaceSync.
const (
	methodNotifySpaceUpdate   = "com.atproto.space.notifySpaceUpdate"
	methodConfirmRegistration = "com.atproto.space.confirmRegistration"
)

// ErrRegistrationNotConfirmed reports that an endpoint did not echo the
// challenge of confirmRegistration, so it must not be registered.
var ErrRegistrationNotConfirmed = errors.New("registration not confirmed")

// NormalizeEndpoint returns endpoint without a trailing slash, the form
// registrations are stored and delivered under.
func NormalizeEndpoint(endpoint string) string {
	return strings.TrimRight(endpoint, "/")
}

// ConfirmRegistration asks endpoint to confirm it issued token for space, as
// the space host must before registering it: it POSTs confirmRegistration with
// a fresh challenge and requires the endpoint to echo it back.
func ConfirmRegistration(
	ctx context.Context,
	client *http.Client,
	space habitat_syntax.SpaceURI,
	endpoint string,
	token string,
) error {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("generate challenge: %w", err)
	}
	challenge := hex.EncodeToString(raw[:])
	body, err := json.Marshal(map[string]string{
		"space": space.String(), "token": token, "challenge": challenge,
	})
	if err != nil {
		return fmt.Errorf("marshal confirmRegistration: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()
	resp, err := postJSON(ctx, client, endpoint, methodConfirmRegistration, body)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRegistrationNotConfirmed, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%w: status %d", ErrRegistrationNotConfirmed, resp.StatusCode)
	}
	var out struct {
		Challenge string `json:"challenge"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil {
		return fmt.Errorf("%w: decode response: %w", ErrRegistrationNotConfirmed, err)
	}
	if out.Challenge != challenge {
		return fmt.Errorf("%w: wrong challenge", ErrRegistrationNotConfirmed)
	}
	return nil
}

func postJSON(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	method string,
	body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, endpoint+"/xrpc/"+method, bytes.NewReader(body),
	)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	return client.Do(req)
}

// notifyWebhooks queues a delivery of update to every endpoint registered for
// space through authorizeSpaceSync; the [Sender] makes them, retrying those
// that fail in a way that may pass. A registration whose credential has
// expired is sent registrationExpired in place of its first update after
// expiry and nothing after, unless includeLapsed is set, which a deletion
// notice is: it reaches lapsed registrations too.
//
// The jobs are inserted in the background: a write made inside a caller's
// transaction notifies before that transaction commits, and on SQLite an
// insert would wait on its write lock. Queueing is best-effort: a syncer that
// misses an update sees the gap in spaceRev at its next one.
func (d *Deliverer) notifyWebhooks(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	spaceRev syntax.TID,
	update any,
	includeLapsed bool,
) {
	hooks, err := d.store.ListWebhooks(ctx, space)
	if err != nil {
		slog.ErrorContext(ctx, "notify: list webhooks", "err", err, "space", space)
		return
	}
	var deliveries []DeliveryArgs
	for _, h := range hooks {
		payload := update
		expired := !d.now().Before(h.ExpiresAt)
		expiryNotice := expired && !includeLapsed
		if expiryNotice {
			if h.ExpiryNotified {
				continue
			}
			payload = comatproto.ComAtprotoSpaceNotifySpaceUpdateRegistrationExpired{
				SpaceRev: spaceRev.String(),
			}
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			slog.ErrorContext(ctx, "notify: marshal notifySpaceUpdate", "err", err)
			return
		}
		deliveries = append(deliveries, DeliveryArgs{
			Space:        space,
			Endpoint:     h.Endpoint,
			TokenHash:    tokenHash(h.Token),
			Update:       raw,
			ExpiryNotice: expiryNotice,
		})
	}
	if len(deliveries) == 0 {
		return
	}
	// Queueing outlives the originating request, so drop ctx's cancellation
	// while keeping its trace context.
	ctx = context.WithoutCancel(ctx)
	d.queueing.Go(func() {
		for _, args := range deliveries {
			if _, err := d.jobs.Insert(ctx, args, nil); err != nil {
				slog.ErrorContext(ctx, "notify: queue notifySpaceUpdate",
					"err", err, "endpoint", args.Endpoint)
			}
		}
	})
}

// NotifyWriterRemoved tells registered endpoints a repo was removed from the
// space's writer set, with the revisions the removal was sequenced at.
func (d *Deliverer) NotifyWriterRemoved(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) {
	d.notifyWebhooks(ctx, space, spaceRev, comatproto.ComAtprotoSpaceDefsRepoRemoved{
		Repo: repo.String(), SpaceRev: spaceRev.String(), PrevSpaceRev: prevSpaceRev.String(),
	}, false)
}

// repoWriteUpdate is the notifySpaceUpdate payload for a write.
func repoWriteUpdate(
	repo syntax.DID,
	rev syntax.TID,
	hash []byte,
	spaceRev syntax.TID,
	prevSpaceRev syntax.TID,
) comatproto.ComAtprotoSpaceDefsRepoWrite {
	return comatproto.ComAtprotoSpaceDefsRepoWrite{
		Repo:         repo.String(),
		RepoRev:      rev.String(),
		Data:         atdata.Bytes(hash),
		SpaceRev:     spaceRev.String(),
		PrevSpaceRev: prevSpaceRev.String(),
	}
}

// spaceDeletedUpdate is the notifySpaceUpdate payload for a deleted space.
func spaceDeletedUpdate() comatproto.ComAtprotoSpaceNotifySpaceUpdateSpaceDeleted {
	return comatproto.ComAtprotoSpaceNotifySpaceUpdateSpaceDeleted{}
}
