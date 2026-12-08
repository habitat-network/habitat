// Package recordwire holds the XRPC inputs whose generated types can't carry
// what pear accepts. Lexicon unions decode only the members they name, so the
// space policy in createSpace/updateSpace (an org.atgrp or relationspace
// policy is not one of com.atproto.space's) is kept as raw JSON, and each
// applyWrites op is parsed by its $type fragment so both the com.atproto and
// network.habitat prefixes are accepted.
package recordwire

import (
	"encoding/json"

	"github.com/habitat-network/habitat/api/comatproto"
)

// SpaceApplyWritesInput is com.atproto.space.applyWrites's input. Each write
// is parsed by parseApplyWritesOp.
type SpaceApplyWritesInput struct {
	comatproto.SpaceApplyWrites_Input
	Writes []json.RawMessage `json:"writes"`
}

// SpaceCreateSpaceInput is com.atproto.space.createSpace's input.
type SpaceCreateSpaceInput struct {
	comatproto.SpaceCreateSpace_Input
	Policy json.RawMessage `json:"policy"`
}

// SpaceUpdateSpaceInput is com.atproto.space.updateSpace's input.
type SpaceUpdateSpaceInput struct {
	comatproto.SpaceUpdateSpace_Input
	Policy json.RawMessage `json:"policy"`
}
