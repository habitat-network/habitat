package helpers

import (
	"context"
	"errors"
	"net/http"

	"github.com/fxamacker/cbor/v2"
	"github.com/habitat-network/habitat/internal/credentials"
)

// Basic is HTTP basic auth. Credential.Data is the CBOR encoding of
// BasicCredential.
type Basic struct{}

// BasicCredential is the secret part of a basic auth connection.
type BasicCredential struct {
	Username string `cbor:"username"`
	Password string `cbor:"password"`
}

// Fields is username and password.
func (Basic) Fields() []credentials.Field {
	return []credentials.Field{
		{Name: "username", Label: "Username"},
		{Name: "password", Label: "Password", Secret: true},
	}
}

// Submit stores the username and password.
func (Basic) Submit(
	_ context.Context,
	values map[string]string,
	_ credentials.IntegrationConfig,
) (credentials.Credential, credentials.Params, error) {
	if values["username"] == "" || values["password"] == "" {
		return credentials.Credential{}, nil, errors.New("username and password are required")
	}
	data, err := cbor.Marshal(
		BasicCredential{Username: values["username"], Password: values["password"]},
	)
	if err != nil {
		return credentials.Credential{}, nil, err
	}
	return credentials.Credential{Data: data}, nil, nil
}

// Authorize sets the Authorization header.
func (Basic) Authorize(req *http.Request, src credentials.Source) error {
	var c BasicCredential
	if err := cbor.Unmarshal(src.Credential.Data, &c); err != nil {
		return errors.New("basic: credential data is not a BasicCredential")
	}
	req.SetBasicAuth(c.Username, c.Password)
	return nil
}
