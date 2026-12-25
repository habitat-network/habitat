package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
)

// admissionTimeout bounds a check that outlives its request. It is longer than
// the directory gives its own lookups, because requests waiting for the same
// handle share this one's lookup, and fail if it is cut short.
const admissionTimeout = 30 * time.Second

// admission decides whether a token was meant for the MCP endpoint it is
// presented to.
type admission struct {
	// base is the MCP server's URL, the audience that covers every org.
	base    string
	dir     identity.Directory
	refused metric.Int64Counter
}

func newAdmission(origin string, dir identity.Directory, meter metric.Meter) admission {
	// Creation only fails for an invalid name, and the counter returned with
	// the error is safe to use.
	refused, _ := meter.Int64Counter(
		"mcp.admission.refused",
		metric.WithUnit("Item"),
		metric.WithDescription("counts MCP requests whose token wasn't issued for the endpoint"),
	)
	return admission{base: origin + Path, dir: dir, refused: refused}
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
					"org", org.String(), "panic", r)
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
