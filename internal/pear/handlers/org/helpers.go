package org

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/habitat-network/habitat/internal/httpx"
)

// handleLabelRegex matches the group handles atgrp's CreateGroup takes: a
// single lowercase label (e.g. "acme"), not a full dotted handle, with no
// hyphen, which is what joins a member's name to its group's in the member's
// handle (see hive.MemberLabel), and short enough to leave room for that name.
var handleLabelRegex = regexp.MustCompile(`^[a-z0-9]{1,32}$`)

// parseHandle validates that handleStr is a single label suitable for use as
// the group's subdomain (e.g. "acme"), not a full dotted handle.
func parseHandle(ctx context.Context, w http.ResponseWriter, handleStr string) bool {
	if !handleLabelRegex.MatchString(handleStr) {
		httpx.WriteInvalidRequest(ctx, w, fmt.Sprintf("invalid handle: %s", handleStr), nil)
		return false
	}
	return true
}

// writeHandleTaken answers a group creation whose handle already belongs to
// another identity, so clients can tell it apart from a server failure.
func writeHandleTaken(ctx context.Context, w http.ResponseWriter) {
	httpx.WriteError(ctx, w, "HandleTaken", "handle is already taken", http.StatusConflict)
}
