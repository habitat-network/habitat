package pearserver

// Query parameter structs for the XRPC queries pear serves. indigo's lexgen
// generates client calls with positional arguments, not params types.

// memberspaceListMembersParams represents the input parameters for com.atproto.memberspace.listMembers
type memberspaceListMembersParams struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int64  `json:"limit,omitempty"`
	Space  string `json:"space"`
}

// spaceExportSpaceMetaParams represents the input parameters for com.atproto.space.exportSpaceMeta
type spaceExportSpaceMetaParams struct {
	Space string `json:"space"`
}

// spaceGetBlobParams represents the input parameters for com.atproto.space.getBlob
type spaceGetBlobParams struct {
	Cid   string `json:"cid"`
	Repo  string `json:"repo"`
	Space string `json:"space"`
}

// spaceGetLatestCommitParams represents the input parameters for com.atproto.space.getLatestCommit
type spaceGetLatestCommitParams struct {
	Repo  string `json:"repo"`
	Space string `json:"space"`
}

// spaceGetRecordParams represents the input parameters for com.atproto.space.getRecord
type spaceGetRecordParams struct {
	Collection string `json:"collection"`
	Repo       string `json:"repo"`
	Rkey       string `json:"rkey"`
	Space      string `json:"space"`
}

// spaceGetRepoParams represents the input parameters for com.atproto.space.getRepo
type spaceGetRepoParams struct {
	Repo  string `json:"repo"`
	Space string `json:"space"`
}

// spaceGetSpaceParams represents the input parameters for com.atproto.space.getSpace
type spaceGetSpaceParams struct {
	Space string `json:"space"`
}

// spaceListBlobsParams represents the input parameters for com.atproto.space.listBlobs
type spaceListBlobsParams struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int64  `json:"limit,omitempty"`
	Repo   string `json:"repo"`
	Space  string `json:"space"`
}

// spaceListRecordsParams represents the input parameters for com.atproto.space.listRecords
type spaceListRecordsParams struct {
	Collection    string `json:"collection,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
	ExcludeValues bool   `json:"excludeValues,omitempty"`
	Limit         int64  `json:"limit,omitempty"`
	Repo          string `json:"repo"`
	Space         string `json:"space"`
}

// spaceListRepoOpsParams represents the input parameters for com.atproto.space.listRepoOps
type spaceListRepoOpsParams struct {
	Cursor        string `json:"cursor,omitempty"`
	ExcludeValues bool   `json:"excludeValues,omitempty"`
	Limit         int64  `json:"limit,omitempty"`
	Repo          string `json:"repo"`
	Since         string `json:"since,omitempty"`
	Space         string `json:"space"`
}

// spaceListSpacesParams represents the input parameters for com.atproto.space.listSpaces
type spaceListSpacesParams struct {
	Cursor    string `json:"cursor,omitempty"`
	Limit     int64  `json:"limit,omitempty"`
	SpaceDid  string `json:"spaceDid,omitempty"`
	SpaceType string `json:"spaceType,omitempty"`
}

// spaceListWritersParams represents the input parameters for com.atproto.space.listWriters
type spaceListWritersParams struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int64  `json:"limit,omitempty"`
	Space  string `json:"space"`
}

// actorGetProfilesParams represents the input parameters for network.habitat.actor.getProfiles
type actorGetProfilesParams struct {
	Dids []string `json:"dids"`
	Org  string   `json:"org,omitempty"`
}

// llmListConnectionsParams represents the input parameters for network.habitat.llm.listConnections
type llmListConnectionsParams struct {
	Org string `json:"org"`
}

// mcpListServersParams represents the input parameters for network.habitat.mcp.listServers
type mcpListServersParams struct {
	Org string `json:"org"`
}

// relationshipCheckSpaceRelationParams represents the input parameters for network.habitat.relationship.checkSpaceRelation
type relationshipCheckSpaceRelationParams struct {
	Relation    string `json:"relation"`
	Space       string `json:"space"`
	Subject     string `json:"subject"`
	SubjectRole string `json:"subjectRole"`
}

// relationshipCheckUserRelationParams represents the input parameters for network.habitat.relationship.checkUserRelation
type relationshipCheckUserRelationParams struct {
	Relation string `json:"relation"`
	Space    string `json:"space"`
	Subject  string `json:"subject"`
}

// relationshipListRelatedSpacesParams represents the input parameters for network.habitat.relationship.listRelatedSpaces
type relationshipListRelatedSpacesParams struct {
	Did       string `json:"did"`
	Relation  string `json:"relation"`
	SpaceType string `json:"spaceType,omitempty"`
}

// relationshipListRelationsParams represents the input parameters for network.habitat.relationship.listRelations
type relationshipListRelationsParams struct {
	Relation    string `json:"relation,omitempty"`
	Space       string `json:"space"`
	SubjectDid  string `json:"subjectDid,omitempty"`
	SubjectType string `json:"subjectType,omitempty"`
}

// relationshipResolveRelationsParams represents the input parameters for network.habitat.relationship.resolveRelations
type relationshipResolveRelationsParams struct {
	Relation string `json:"relation"`
	Space    string `json:"space"`
}

// relationshipResolveSpacesParams represents the input parameters for network.habitat.relationship.resolveSpaces
type relationshipResolveSpacesParams struct {
	Relation string `json:"relation,omitempty"`
	Space    string `json:"space"`
}

// searchListCollectionsParams represents the input parameters for network.habitat.search.listCollections
type searchListCollectionsParams struct {
	Org string `json:"org"`
}

// spaceSearchRecordsParams represents the input parameters for network.habitat.space.searchRecords
type spaceSearchRecordsParams struct {
	Collection    []string `json:"collection,omitempty"`
	Cursor        string   `json:"cursor,omitempty"`
	Limit         int64    `json:"limit,omitempty"`
	Org           string   `json:"org,omitempty"`
	Q             string   `json:"q"`
	Repo          string   `json:"repo,omitempty"`
	SnippetLength int64    `json:"snippetLength,omitempty"`
	Space         string   `json:"space,omitempty"`
}
