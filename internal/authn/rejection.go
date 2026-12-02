package authn

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/internal/httpx"
)

// rejectionKind is how the response-writing Validate methods answer a
// rejected credential. It keeps their responses what they were before
// verification was separated from answering.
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
// [ErrInvalidCredential], and cause when there is one.
type rejection struct {
	kind  rejectionKind
	msg   string
	cause error
}

func reject(kind rejectionKind, msg string, cause error) *rejection {
	return &rejection{kind: kind, msg: msg, cause: cause}
}

func (e *rejection) Error() string {
	if e.cause == nil {
		return fmt.Sprintf("%s: %s", ErrInvalidCredential, e.msg)
	}
	return fmt.Sprintf("%s: %s: %s", ErrInvalidCredential, e.msg, e.cause)
}

func (e *rejection) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrInvalidCredential}
	}
	return []error{ErrInvalidCredential, e.cause}
}

// writeVerifyError answers err, from verifying a credential, on w as the
// Validate methods always have.
func writeVerifyError(ctx context.Context, w http.ResponseWriter, err error) {
	rejected, ok := errors.AsType[*rejection](err)
	if !ok {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	switch rejected.kind {
	case rejectInvalidRequest:
		httpx.WriteInvalidRequest(ctx, w, rejected.msg, rejected.cause)
	case rejectRevoked:
		httpx.WriteError(ctx, w, "CredentialRevoked", rejected.msg, http.StatusUnauthorized)
	case rejectUnauthorized:
		httpx.WriteUnauthorized(ctx, w, rejected.msg, rejected.cause)
	}
}
