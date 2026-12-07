// Package recordwire holds the XRPC input and output types for endpoints whose
// lexicons carry a record value (`unknown`) or a space policy (an open union).
//
// indigo's lexgen types an `unknown` as a lexutil.LexiconTypeDecoder, which
// only holds record types registered with lexutil and fails on any other, and
// its unions decode only the members the lexicons name, dropping any other.
// Pear stores and serves records of any collection under policies such as
// org.atgrp.policy, so these types embed the generated ones and carry those
// fields as plain JSON.
package recordwire

import (
	"encoding/json"

	comatproto "github.com/bluesky-social/indigo/api/atproto"

	"github.com/habitat-network/habitat/api/habitat"
)

// SpaceGetRecordOutput is com.atproto.space.getRecord's output.
type SpaceGetRecordOutput struct {
	comatproto.SpaceGetRecord_Output
	Value map[string]any `json:"value"`
}

// SpaceListRecordsRecord is a com.atproto.space.listRecords#record.
type SpaceListRecordsRecord struct {
	comatproto.SpaceListRecords_Record
	Value map[string]any `json:"value,omitempty"`
}

// SpaceListRecordsOutput is com.atproto.space.listRecords's output.
type SpaceListRecordsOutput struct {
	comatproto.SpaceListRecords_Output
	Records []SpaceListRecordsRecord `json:"records"`
}

// SpaceListRepoOpsOpEntry is a com.atproto.space.listRepoOps#opEntry.
type SpaceListRepoOpsOpEntry struct {
	comatproto.SpaceListRepoOps_OpEntry
	Value map[string]any `json:"value,omitempty"`
}

// SpaceListRepoOpsOutput is com.atproto.space.listRepoOps's output.
type SpaceListRepoOpsOutput struct {
	comatproto.SpaceListRepoOps_Output
	Ops []SpaceListRepoOpsOpEntry `json:"ops"`
}

// SpacePutRecordInput is com.atproto.space.putRecord's input.
type SpacePutRecordInput struct {
	comatproto.SpacePutRecord_Input
	Record any `json:"record"`
}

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

// SpaceSearchRecordsRecord is a network.habitat.space.searchRecords#record.
type SpaceSearchRecordsRecord struct {
	habitat.SpaceSearchRecords_Record
	Value map[string]any `json:"value"`
}

// SpaceSearchRecordsOutput is network.habitat.space.searchRecords's output.
type SpaceSearchRecordsOutput struct {
	habitat.SpaceSearchRecords_Output
	Records []SpaceSearchRecordsRecord `json:"records"`
}

// McpSearchRecord is a network.habitat.mcp.search#record.
type McpSearchRecord struct {
	habitat.McpSearch_Record
	Value map[string]any `json:"value,omitempty"`
}

// McpSearchResult is a network.habitat.mcp.search#result.
type McpSearchResult struct {
	habitat.McpSearch_Result
	Record *McpSearchRecord `json:"record,omitempty"`
}

// McpSearchOutput is network.habitat.mcp.search's output.
type McpSearchOutput struct {
	habitat.McpSearch_Output
	Results []McpSearchResult `json:"results"`
}
