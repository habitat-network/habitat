package scope

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/lexicon"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/lexicons"
)

var (
	// ErrUnsupported is returned for scopes of a kind this package does not
	// handle, such as atproto, transition:generic or repo:.
	ErrUnsupported = errors.New("unsupported scope resource")
	// ErrMalformed is returned for a scope of a supported kind that does not
	// parse.
	ErrMalformed = errors.New("malformed scope")
)

// Parse parses raw into the operations it grants. self is the account
// granting it: a space: scope without an authority, or with "self", means
// self's spaces. Syntax is checked by indigo's [auth.ParsePermissionString].
func Parse(raw string, self syntax.DID) ([]Scope, error) {
	out, err := parse(raw, self)
	if err != nil && !errors.Is(err, ErrUnsupported) {
		err = fmt.Errorf("%w %q: %w", ErrMalformed, raw, err)
	}
	return out, err
}

func parse(raw string, self syntax.DID) ([]Scope, error) {
	if raw == "" || len(raw) > 2000 || strings.ContainsAny(raw, " \t\n\r") {
		return nil, fmt.Errorf("invalid length or whitespace")
	}
	generic, err := auth.ParseGenericScope(raw)
	if err != nil {
		return nil, err
	}
	for _, values := range generic.Params {
		if slices.Contains(values, "") {
			// indigo reads an empty selector as an omitted one, which would
			// widen it to its default.
			return nil, fmt.Errorf("empty scope parameter")
		}
	}
	switch generic.Resource {
	case "space", "rpc", "include":
	case "credential":
		return parseCredential(generic)
	default:
		return nil, fmt.Errorf("%w %q", ErrUnsupported, generic.Resource)
	}
	perm, err := auth.ParsePermissionString(raw)
	if err != nil {
		return nil, err
	}
	if perm.Resource != "include" {
		return expand(*perm, self)
	}
	set, ok := permissionSets[perm.NSID]
	if !ok {
		return nil, fmt.Errorf("unknown permission set %q", perm.NSID)
	}
	if perm.Audience != "" {
		return nil, fmt.Errorf("permission set %q does not take an audience", perm.NSID)
	}
	var out []Scope
	for _, entry := range set {
		expanded, err := expand(auth.Permission{
			Resource: entry.Resource, Collection: entry.Collection, Action: entry.Action,
			Endpoint: entry.LXM, Audience: entry.Audience, SpaceType: entry.SpaceType,
			Authority: entry.Authority, SpaceKey: entry.SpaceKey, Manage: entry.Manage,
		}, self)
		if err != nil {
			return nil, err
		}
		out = append(out, expanded...)
	}
	return out, nil
}

// expand splits a space: or rpc: permission into one Scope per operation.
func expand(perm auth.Permission, self syntax.DID) ([]Scope, error) {
	switch perm.Resource {
	case "rpc":
		var out []Scope
		for _, method := range perm.Endpoint {
			out = append(out, RPC{Method: Selector(method), Aud: Selector(perm.Audience)})
		}
		return out, nil
	case "space":
		return expandSpace(perm, self), nil
	default:
		return nil, fmt.Errorf("%w %q in a permission set", ErrUnsupported, perm.Resource)
	}
}

func expandSpace(perm auth.Permission, self syntax.DID) []Scope {
	base := Space{
		Type: Selector(perm.SpaceType), Authority: Selector(perm.Authority),
		Key: Selector(perm.SpaceKey),
	}
	if base.Authority == "" || base.Authority == "self" {
		base.Authority = Selector(self.String())
	}
	if base.Key == "" {
		base.Key = Any
	}
	collections := perm.Collection
	if len(collections) == 0 {
		collections = declaredCollections[perm.SpaceType]
	}
	if len(collections) == 0 && base.Type != Any {
		// A type this package has no declaration for: keep "its declared
		// collections" as a grant that covers only itself.
		collections = []string{string(Declared)}
	}
	actions := perm.Action
	if len(actions) == 0 {
		for _, action := range recordActions {
			actions = append(actions, string(action))
		}
	}
	var out []Scope
	for _, raw := range actions {
		grant := base
		grant.Action = Action(raw)
		if grant.Action.isRead() {
			out = append(out, grant)
			continue
		}
		// A wildcard type without collections grants no writes.
		for _, collection := range collections {
			grant.Collection = Selector(collection)
			out = append(out, grant)
		}
	}
	for _, raw := range perm.Manage {
		grant := base
		grant.Action, grant.Manage = Action(raw), true
		out = append(out, grant)
	}
	return out
}

// permissionSets and declaredCollections come from the lexicons bundled with
// Habitat (org.atgrp's and Habitat's own network.habitat ones): the permission
// sets include: scopes name, and the collections each space type declares.
// permissionSetInfo and spaceTitles keep their display text for [Describe].
var (
	bundled             = loadDeclarations()
	permissionSets      = bundled.sets
	declaredCollections = bundled.collections
)

type declarations struct {
	sets        map[string][]lexicon.SchemaPermission
	collections map[string][]string
	setInfo     map[string]lexicon.SchemaPermissionSet
	spaceTitles map[string]string
}

func loadDeclarations() declarations {
	d := declarations{
		sets:        make(map[string][]lexicon.SchemaPermission),
		collections: make(map[string][]string),
		setInfo:     make(map[string]lexicon.SchemaPermissionSet),
		spaceTitles: make(map[string]string),
	}
	for _, bundle := range []fs.FS{lexicons.AtgrpPermissions, lexicons.HabitatPermissions} {
		err := fs.WalkDir(bundle, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(bundle, path)
			if err != nil {
				return err
			}
			var doc struct {
				ID   string `json:"id"`
				Defs struct {
					Main struct {
						lexicon.SchemaPermissionSet
						Collections []string `json:"collections"`
					} `json:"main"`
				} `json:"defs"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			main := doc.Defs.Main
			switch main.Type {
			case "permission-set":
				d.sets[doc.ID] = main.Permissions
				d.setInfo[doc.ID] = main.SchemaPermissionSet
			case "space":
				d.collections[doc.ID] = main.Collections
				if main.Title != nil {
					d.spaceTitles[doc.ID] = *main.Title
				}
			default:
				return fmt.Errorf("unexpected permission declaration %s", doc.ID)
			}
			return nil
		})
		if err != nil {
			panic(err)
		}
	}
	return d
}
