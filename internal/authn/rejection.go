package authn

import (
	"errors"
	"fmt"
)

// rejectionKind is how a rejected credential is answered (see
// authnhttp.WriteError).
type rejectionKind int

const (
	// rejectUnauthorized answers 401 Unauthorized.
	rejectUnauthorized rejectionKind = iota
	// rejectInvalidRequest answers 400 InvalidRequest.
	rejectInvalidRequest
	// rejectRevoked answers 401 CredentialRevoked.
	rejectRevoked
)

// rejection is a credential that failed verification. It always wraps
// [ErrInvalidCredential], as [ErrMalformedCredential] when it is answered as
// an invalid request, and cause when there is one.
type rejection struct {
	kind  rejectionKind
	msg   string
	cause error
	// name, when set, is the XRPC error name the credential is refused
	// with, as 401 with no WWW-Authenticate (service auth's names).
	name string
}

func reject(kind rejectionKind, msg string, cause error) *rejection {
	return &rejection{kind: kind, msg: msg, cause: cause}
}

// rejectNamed is a 401 refusal under its own XRPC error name.
func rejectNamed(name, msg string, cause error) *rejection {
	return &rejection{kind: rejectUnauthorized, msg: msg, cause: cause, name: name}
}

func (e *rejection) Error() string {
	if e.cause == nil {
		return fmt.Sprintf("%s: %s", ErrInvalidCredential, e.msg)
	}
	return fmt.Sprintf("%s: %s: %s", ErrInvalidCredential, e.msg, e.cause)
}

func (e *rejection) Unwrap() []error {
	errs := []error{ErrInvalidCredential}
	if e.kind == rejectInvalidRequest {
		errs = []error{ErrMalformedCredential}
	}
	if e.cause != nil {
		errs = append(errs, e.cause)
	}
	return errs
}

// Reason is the short reason err's credential failed verification, as clients
// are told it. It is empty when err is not a credential that failed.
func Reason(err error) string {
	rejected, ok := errors.AsType[*rejection](err)
	if !ok {
		return ""
	}
	return rejected.msg
}

// ErrorName is the XRPC error name err's credential is refused with, when
// its verification gave it one (service auth's AuthMissing, BadJwt, ...).
// It is empty otherwise.
func ErrorName(err error) string {
	rejected, ok := errors.AsType[*rejection](err)
	if !ok {
		return ""
	}
	return rejected.name
}
