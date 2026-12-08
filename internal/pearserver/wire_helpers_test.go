package pearserver_test

import "github.com/habitat-network/habitat/api/comatproto"

// Request and response bodies with record values and policies as plain Go
// maps and structs, which are easier to build and assert on than the
// generated types' json.RawMessage fields.

// putRecordInput is a com.atproto.space.putRecord request body.
type putRecordInput struct {
	Space      string `json:"space"`
	Repo       string `json:"repo"`
	Collection string `json:"collection"`
	Rkey       string `json:"rkey"`
	Record     any    `json:"record"`
}

// createSpaceInput is a com.atproto.space.createSpace request body.
type createSpaceInput struct {
	SpaceType string  `json:"spaceType"`
	Skey      *string `json:"skey,omitempty"`
	Policy    any     `json:"policy"`
}

// getRecordOutput decodes a com.atproto.space.getRecord response with its
// value as a map, for assertions.
type getRecordOutput struct {
	comatproto.SpaceGetRecord_Output
	Value map[string]any `json:"value"`
}

// listRecordsOutput decodes a com.atproto.space.listRecords response with
// values as maps.
type listRecordsOutput struct {
	comatproto.SpaceListRecords_Output
	Records []struct {
		comatproto.SpaceListRecords_Record
		Value map[string]any `json:"value,omitempty"`
	} `json:"records"`
}

// listRepoOpsOutput decodes a com.atproto.space.listRepoOps response with
// values as maps.
type listRepoOpsOutput struct {
	comatproto.SpaceListRepoOps_Output
	Ops []struct {
		comatproto.SpaceListRepoOps_OpEntry
		Value map[string]any `json:"value,omitempty"`
	} `json:"ops"`
}
