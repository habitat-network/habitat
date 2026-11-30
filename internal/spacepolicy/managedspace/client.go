package managedspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

const checkAccessMethod syntax.NSID = "com.atproto.managedspace.checkAccess"

// maxResponse bounds the managing app's answer.
const maxResponse = 4096

// KeySource returns a signing key for an account this host holds keys for.
// hive.Hive implements it.
type KeySource interface {
	PrivateKeyForDID(ctx context.Context, did syntax.DID) (atcrypto.PrivateKey, error)
}

// Client is a [Checker] that calls the managing app's checkAccess with service
// auth from the space's authority.
type Client struct {
	dir  identity.Directory
	keys KeySource
	http *http.Client
}

// NewClient returns a Client that resolves managing apps through dir and signs
// as authorities with keys.
func NewClient(dir identity.Directory, keys KeySource, httpClient *http.Client) *Client {
	return &Client{dir: dir, keys: keys, http: httpClient}
}

// CheckAccess implements [Checker].
func (c *Client) CheckAccess(
	ctx context.Context,
	managingApp string,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	client *spacepolicy.ClientID,
) (Access, error) {
	did, service, ok := strings.Cut(managingApp, "#")
	if !ok || did == "" || service == "" {
		return Access{}, fmt.Errorf("managing app %q is not a did#serviceId reference", managingApp)
	}
	appDID, err := syntax.ParseDID(did)
	if err != nil {
		return Access{}, fmt.Errorf("managing app: %w", err)
	}
	ident, err := c.dir.LookupDID(ctx, appDID)
	if err != nil {
		return Access{}, fmt.Errorf("resolve managing app: %w", err)
	}
	endpoint := ident.GetServiceEndpoint(service)
	if endpoint == "" {
		return Access{}, fmt.Errorf("managing app %q has no such service", managingApp)
	}

	authority := space.SpaceAuthority()
	key, err := c.keys.PrivateKeyForDID(ctx, authority)
	if err != nil {
		// An authority on another host can't be signed for here, so the managing
		// app can't be asked on its behalf.
		return Access{}, fmt.Errorf("sign as space authority: %w", err)
	}
	method := checkAccessMethod
	token, err := utils.ServiceAuthToken(key, authority, appDID.String(), &method, nil)
	if err != nil {
		return Access{}, fmt.Errorf("sign service auth: %w", err)
	}

	query := url.Values{"space": {space.String()}, "repo": {repo.String()}}
	if client != nil {
		query.Set("clientId", string(*client))
	}
	target := strings.TrimSuffix(endpoint, "/") + "/xrpc/" + method.String() + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return Access{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return Access{}, fmt.Errorf("call managing app: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Access{}, fmt.Errorf("managing app answered status %d", resp.StatusCode)
	}
	var out comatproto.ComAtprotoManagedspaceCheckAccessOutput
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&out); err != nil {
		return Access{}, errors.Join(errors.New("decode managing app answer"), err)
	}
	return Access{Read: out.Read, Write: out.Write}, nil
}

// ErrDisabled is returned by [Disabled].
var ErrDisabled = errors.New("managedspace access checks are disabled")

// Disabled is a [Checker] that fails every check, for hosts and tests with no
// managing apps to ask.
type Disabled struct{}

// CheckAccess implements [Checker].
func (Disabled) CheckAccess(
	context.Context, string, habitat_syntax.SpaceURI, syntax.DID, *spacepolicy.ClientID,
) (Access, error) {
	return Access{}, ErrDisabled
}
