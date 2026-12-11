package authn

// ValidatorMethod is a way a request authenticates. A handler names the
// ones it accepts to [Authenticator.Authenticate].
type ValidatorMethod int

const (
	// ValidatorMethodNone is the zero value: no method.
	ValidatorMethodNone ValidatorMethod = iota
	ValidatorMethodOAuth
	ValidatorMethodServiceAuth
	ValidatorMethodSpaceCredential
)

// String names the method, as recorded on request spans.
func (m ValidatorMethod) String() string {
	switch m {
	case ValidatorMethodOAuth:
		return "oauth"
	case ValidatorMethodServiceAuth:
		return "service_auth"
	case ValidatorMethodSpaceCredential:
		return "space_credential"
	}
	return "none"
}
