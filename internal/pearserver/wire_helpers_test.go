package pearserver_test

// Request bodies for the endpoints whose generated input types can't carry an
// arbitrary record or an org.atgrp/relationspace policy; see
// internal/recordwire.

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
