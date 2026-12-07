package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/riverqueue/river"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// maxDeliveryAttempts is how many times a notification is attempted before it
// is dropped.
const maxDeliveryAttempts = 5

// DeliveryArgs is the job that delivers one notifySpaceUpdate to one
// registered endpoint. It names the registration by a hash of its token, so
// the token itself stays out of the job queue; the [Sender] looks it up.
type DeliveryArgs struct {
	Space    habitat_syntax.SpaceURI `json:"space"`
	Endpoint string                  `json:"endpoint"`
	// TokenHash is the hex SHA-256 of the registration's token.
	TokenHash string `json:"tokenHash"`
	// Update is the notifySpaceUpdate update union, as JSON.
	Update json.RawMessage `json:"update"`
	// ExpiryNotice is set for the registrationExpired notice, which is
	// recorded once delivered so it isn't sent again.
	ExpiryNotice bool `json:"expiryNotice,omitempty"`
}

// Kind implements [river.JobArgs].
func (DeliveryArgs) Kind() string { return "notify_space_update" }

// InsertOpts implements [river.JobArgsWithInsertOpts].
func (DeliveryArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: maxDeliveryAttempts}
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Sender is the River worker that delivers queued notifications.
type Sender struct {
	river.WorkerDefaults[DeliveryArgs]

	store  Store
	client *http.Client
}

// SenderOption configures a [Sender].
type SenderOption func(*Sender)

// WithWebhookClient sets the client notifications are delivered with. The
// default only connects to public internet addresses, since endpoints are
// supplied by whoever calls authorizeSpaceSync.
func WithWebhookClient(c *http.Client) SenderOption {
	return func(s *Sender) { s.client = c }
}

// NewSender returns a Sender that reads registrations from store.
func NewSender(store Store, opts ...SenderOption) *Sender {
	s := &Sender{store: store, client: httpx.NewPublicClient()}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Timeout implements [river.Worker].
func (s *Sender) Timeout(*river.Job[DeliveryArgs]) time.Duration { return deliveryTimeout }

// Work implements [river.Worker]: it delivers the update to the endpoint, if
// it is still registered. A failure that may pass is retried; a refusal is
// final.
func (s *Sender) Work(ctx context.Context, job *river.Job[DeliveryArgs]) error {
	hooks, err := s.store.ListWebhooks(ctx, job.Args.Space)
	if err != nil {
		return err
	}
	var hook *Webhook
	for _, h := range hooks {
		if h.Endpoint == job.Args.Endpoint && tokenHash(h.Token) == job.Args.TokenHash {
			hook = &h
			break
		}
	}
	if hook == nil {
		// Unregistered since, so nothing is owed.
		return nil
	}
	body, err := json.Marshal(comatproto.ComAtprotoSpaceNotifySpaceUpdateInput{
		Space:  job.Args.Space.AtSpace().String(),
		Token:  hook.Token,
		Update: job.Args.Update,
	})
	if err != nil {
		return river.JobCancel(fmt.Errorf("marshal notifySpaceUpdate: %w", err))
	}
	resp, err := postJSON(ctx, s.client, hook.Endpoint, methodNotifySpaceUpdate, body)
	if errors.Is(err, httpx.ErrNonPublicAddress) {
		return river.JobCancel(err)
	} else if err != nil {
		return fmt.Errorf("deliver to %s: %w", hook.Endpoint, err)
	}
	_ = resp.Body.Close()
	switch status := resp.StatusCode; {
	case status < http.StatusMultipleChoices:
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests,
		status >= http.StatusInternalServerError:
		return fmt.Errorf("delivery to %s failed: status %d", hook.Endpoint, status)
	default:
		return river.JobCancel(
			fmt.Errorf("delivery to %s rejected: status %d", hook.Endpoint, status),
		)
	}
	if job.Args.ExpiryNotice {
		return s.store.MarkWebhookExpiryNotified(ctx, *hook)
	}
	return nil
}
