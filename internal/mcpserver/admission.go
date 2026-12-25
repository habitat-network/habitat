package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var (
	// errNoMCPAudience is for a token whose audience holds no MCP endpoint of
	// this server.
	errNoMCPAudience = errors.New("token wasn't issued for the MCP server")
	// errOtherOrg is for a token whose audience only holds the MCP endpoints
	// of orgs other than the one it was presented to.
	errOtherOrg = errors.New("token was issued for another org's MCP endpoint")
	// errTooManyLookups is for a handle that wasn't looked up because
	// maxAdmissionLookups others were being.
	errTooManyLookups = errors.New("too many lookups in progress")
)

// admissionTimeout bounds a check that outlives its request. It is generous
// because requests waiting for the same handle share this one's lookup, and
// can fail if it is cut short. Most lookups end well before it, but one that
// chains DNS, HTTP and PLC requests may not.
const admissionTimeout = 30 * time.Second

// maxAdmissionLookups is how many handles are looked up at once for checks
// that outlive their requests. The caller picks the handle, and so the host
// asked about it, so without a limit slow hosts would pile lookups up.
const maxAdmissionLookups = 8

// limitedDirectory fails a Lookup with errTooManyLookups, rather than wait,
// while slots is full.
type limitedDirectory struct {
	identity.Directory
	slots chan struct{}
}

func (d limitedDirectory) Lookup(
	ctx context.Context, id syntax.AtIdentifier,
) (*identity.Identity, error) {
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
		return d.Directory.Lookup(ctx, id)
	default:
		return nil, errTooManyLookups
	}
}

// admission decides whether a token was meant for the MCP endpoint it is
// presented to.
type admission struct {
	// base is the MCP server's URL, the audience that covers every org.
	base    string
	dir     identity.Directory
	refused metric.Int64Counter
}

// newAdmission limits the lookups made of dir, since report's outlive their
// requests. check itself has no limit: used within a request, it can be given
// dir as it is.
func newAdmission(origin string, dir identity.Directory, meter metric.Meter) admission {
	// Creation only fails for an invalid name, and the counter returned with
	// the error is safe to use.
	refused, _ := meter.Int64Counter(
		"mcp.admission.refused",
		metric.WithUnit("Item"),
		metric.WithDescription("counts MCP requests whose token wasn't issued for the endpoint"),
	)
	return admission{
		base:    origin + Path,
		dir:     limitedDirectory{Directory: dir, slots: make(chan struct{}, maxAdmissionLookups)},
		refused: refused,
	}
}

// check returns nil if audience covers org's MCP endpoint, and otherwise
// errNoMCPAudience or errOtherOrg. Any other error means org's handle couldn't
// be resolved, so there is no answer. An audience names an org by its DID, so
// the handle is only looked up when there is a DID to compare it with.
func (a admission) check(ctx context.Context, audience []string, org syntax.AtIdentifier) error {
	if slices.Contains(audience, a.base) {
		return nil
	}
	var orgs []syntax.DID
	for _, aud := range audience {
		raw, ok := strings.CutPrefix(aud, a.base+"/")
		if !ok {
			continue
		}
		if did, err := syntax.ParseDID(raw); err == nil {
			orgs = append(orgs, did)
		}
	}
	if len(orgs) == 0 {
		return errNoMCPAudience
	}
	did := org.DID()
	if did == "" {
		ident, err := a.dir.Lookup(ctx, org)
		if err != nil {
			return fmt.Errorf("resolving org: %w", err)
		}
		did = ident.DID
	}
	if !slices.Contains(orgs, did) {
		return errOtherOrg
	}
	return nil
}

// report logs and counts token, which tokens has verified, if check would
// refuse it at org's endpoint. Nothing is refused yet, so it works in the
// background, where a slow lookup or a panic can't affect the request.
//
// Production may slow or drop work done after the response, and lookups are
// limited, so other_org, which can need one, may be undercounted.
func (a admission) report(
	ctx context.Context, tokens TokenVerifier, token string, org syntax.AtIdentifier,
) {
	// The request's context ends with the request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), admissionTimeout)
	go func() {
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "mcp: token couldn't be checked",
					"org", org.String(), "panic", r, "stack", string(debug.Stack()))
			}
		}()
		err := a.check(ctx, tokens.TokenAudience(token), org)
		var reason string
		switch {
		case err == nil:
			return
		case errors.Is(err, errNoMCPAudience):
			reason = "no_scope"
		case errors.Is(err, errOtherOrg):
			reason = "other_org"
		default:
			slog.WarnContext(ctx, "mcp: token couldn't be checked",
				"org", org.String(), "err", err)
			return
		}
		slog.WarnContext(ctx, "mcp: token would be refused",
			"reason", reason, "org", org.String())
		a.refused.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
	}()
}
