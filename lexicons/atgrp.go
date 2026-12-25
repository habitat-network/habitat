// Package lexicons exposes the local permission sets and space declarations
// needed to evaluate scopes, without fetching mutable lexicons at runtime.
package lexicons

import "embed"

// AtgrpPermissions contains the standard group permission sets and space
// declarations. The permission evaluator reads these exact wire contracts.
//
//go:embed org/atgrp/auth*.json org/atgrp/meta.json org/atgrp/members.json org/atgrp/inbox.json
var AtgrpPermissions embed.FS

// HabitatPermissions contains Habitat's own permission sets (the ones the
// Habitat app requests with include:) and the declarations of the space types
// they name.
//
//go:embed network/habitat/auth*.json network/habitat/docs.json
//go:embed network/habitat/docs/comments.json
//go:embed network/habitat/drop.json network/habitat/apps.json
//go:embed network/habitat/connector/*/auth.json
var HabitatPermissions embed.FS
