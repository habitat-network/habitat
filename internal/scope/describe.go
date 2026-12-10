package scope

import (
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/lexicon"
)

// Description is one requested scope as a consent screen shows it: what kind
// of scope it is and the permissions it grants. For an include: scope naming
// a permission set bundled with Habitat, it carries the set's title, detail
// and description and lists the set's permissions; an unknown set has only its
// NSID, for the screen to fall back on.
type Description struct {
	Scope string `json:"scope"`
	// Resource is the scope's kind: "atproto", "transition", "include",
	// "space", "rpc", "blob", "repo", "account", "identity", "mcp_tool",
	// "mcp_res" or "mcp_prompt". It is empty for a scope that does not parse.
	Resource string `json:"resource"`
	// Server and Tools are those of an mcp_* scope: the server's name or "*",
	// and the named tools of an mcp_tool scope (empty for every tool).
	Server      string            `json:"server,omitempty"`
	Tools       []string          `json:"tools,omitempty"`
	NSID        string            `json:"nsid,omitempty"`
	Title       string            `json:"title,omitempty"`
	Detail      string            `json:"detail,omitempty"`
	Description string            `json:"description,omitempty"`
	Permissions []auth.Permission `json:"permissions,omitempty"`
}

// SpaceType is the display text of a space type bundled with Habitat.
type SpaceType struct {
	Title       string   `json:"title,omitempty"`
	Collections []string `json:"collections,omitempty"`
}

// Describe structures raw scopes for a consent screen, the way the atproto
// OAuth provider's consent screen resolves permission sets to their lexicons.
// It also returns the bundled declarations of the space types those scopes
// name, keyed by NSID, so the screen can title them. Unknown sets and space
// types are left for the screen to show by NSID.
func Describe(raws []string) ([]Description, map[string]SpaceType) {
	out := make([]Description, 0, len(raws))
	spaceTypes := make(map[string]SpaceType)
	for _, raw := range raws {
		d := describe(raw)
		for _, perm := range d.Permissions {
			if perm.Resource != "space" {
				continue
			}
			if _, ok := spaceTypes[perm.SpaceType]; ok {
				continue
			}
			title, titled := bundled.spaceTitles[perm.SpaceType]
			collections, declared := declaredCollections[perm.SpaceType]
			if titled || declared {
				spaceTypes[perm.SpaceType] = SpaceType{Title: title, Collections: collections}
			}
		}
		out = append(out, d)
	}
	return out, spaceTypes
}

func describe(raw string) Description {
	d := Description{Scope: raw}
	switch {
	case raw == "atproto":
		d.Resource = "atproto"
		return d
	case strings.HasPrefix(raw, "transition:"):
		d.Resource = "transition"
		return d
	}
	if m, ok, err := ParseMCP(raw); ok {
		if err != nil {
			return d
		}
		d.Resource = string(m.Kind)
		d.Server = string(m.Server)
		d.Tools = m.Tools
		return d
	}
	perm, err := auth.ParsePermissionString(raw)
	if err != nil {
		return d
	}
	d.Resource = perm.Resource
	if perm.Resource != "include" {
		d.Permissions = []auth.Permission{*perm}
		return d
	}
	d.NSID = perm.NSID
	set, ok := bundled.setInfo[perm.NSID]
	if !ok {
		return d
	}
	d.Title, d.Detail, d.Description = deref(set.Title), deref(set.Detail), deref(set.Description)
	for _, entry := range set.Permissions {
		d.Permissions = append(d.Permissions, fromSchema(entry, perm.Audience))
	}
	return d
}

// fromSchema turns a permission set's entry into the permission it grants. An
// entry with inheritAud takes the include: scope's audience.
func fromSchema(entry lexicon.SchemaPermission, aud string) auth.Permission {
	perm := auth.Permission{
		Resource: entry.Resource, Collection: entry.Collection, Action: entry.Action,
		Endpoint: entry.LXM, Audience: entry.Audience, SpaceType: entry.SpaceType,
		Authority: entry.Authority, SpaceKey: entry.SpaceKey, Manage: entry.Manage,
	}
	if entry.InheritAud {
		perm.Audience = aud
	}
	return perm
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
