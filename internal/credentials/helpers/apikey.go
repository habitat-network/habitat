package helpers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/habitat-network/habitat/internal/credentials"
	"golang.org/x/net/http/httpguts"
)

const apiKeyField = "apiKey"

// APIKey is a static API key sent in a header. Header defaults to
// "Authorization" and Format, which must contain exactly one "%s", to
// "Bearer %s". IntegrationConfig.Config keys "header" and "format" override
// both. Credential.Data is the key itself.
type APIKey struct{ Header, Format string }

// Fields is one secret field, "apiKey".
func (APIKey) Fields() []credentials.Field {
	return []credentials.Field{{Name: apiKeyField, Label: "API key", Secret: true}}
}

// Submit stores the key.
func (APIKey) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	key := values[apiKeyField]
	if key == "" {
		return credentials.Credential{}, nil, errors.New("api key is required")
	}
	return credentials.Credential{Data: []byte(key)}, nil, nil
}

// Authorize sets the configured header to the formatted key.
func (a APIKey) Authorize(req *http.Request, src credentials.Source) error {
	header, format := a.Header, a.Format
	if v := src.Integration.Config["header"]; v != "" {
		header = v
	}
	if v := src.Integration.Config["format"]; v != "" {
		format = v
	}
	if header == "" {
		header = "Authorization"
	}
	if format == "" {
		format = "Bearer %s"
	}
	if !httpguts.ValidHeaderFieldName(header) {
		return errors.New("api key: invalid header name")
	}
	// Exactly one %s, and no other verb (a literal percent is written %%).
	rest := strings.ReplaceAll(format, "%%", "")
	if strings.Count(rest, "%") != 1 || strings.Count(rest, "%s") != 1 {
		return errors.New(`api key: format must contain exactly one "%s"`)
	}
	value := strings.Replace(
		strings.ReplaceAll(format, "%%", "\x00"),
		"%s",
		string(src.Credential.Data),
		1,
	)
	value = strings.ReplaceAll(value, "\x00", "%")
	if !httpguts.ValidHeaderFieldValue(value) {
		return errors.New("api key: key is not a valid header value")
	}
	req.Header.Set(header, value)
	return nil
}
