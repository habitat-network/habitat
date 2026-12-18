// Package credential serves the network.habitat.credential methods apps call
// to list an org's connector types, connections and clients, and to remove
// them. Connecting happens on pear's own pages: no method here takes a
// secret or returns one.
package credential

import "github.com/gorilla/schema"

// decoder decodes query parameters into lexicon param structs.
var decoder = schema.NewDecoder()
