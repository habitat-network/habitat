package search

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// ListCollections implements network.habitat.search.listCollections.
func ListCollections(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var params habitat.NetworkHabitatSearchListCollectionsParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, params.Org, "org")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.search.listCollections") {
		return
	}
	configured, err := s.SearchConfig.List(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list search collections: %w", err))
		return
	}
	collections := nsidStrings(configured)
	defaults := nsidStrings(s.SearchConfig.Defaults())
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatSearchListCollectionsOutput{
		Collections: collections,
		Defaults:    defaults,
	})

}

// AddCollection implements network.habitat.search.addCollection.
func AddCollection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatSearchAddCollectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	collection, ok := httpx.ParseNSIDInput(ctx, w, input.Collection, "collection")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.search.addCollection") {
		return
	}
	if err := s.SearchConfig.Add(ctx, org, collection); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
}

// RemoveCollection implements network.habitat.search.removeCollection.
func RemoveCollection(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _, ok := handlers.GroupHostCaller(s, w, r)
	if !ok {
		return
	}
	var input habitat.NetworkHabitatSearchRemoveCollectionInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "reading request body", err)
		return
	}
	org, ok := httpx.ParseDIDInput(ctx, w, input.Org, "org")
	if !ok {
		return
	}
	collection, ok := httpx.ParseNSIDInput(ctx, w, input.Collection, "collection")
	if !ok {
		return
	}
	if !handlers.RequireGroupMethod(w, r, caller, org, "network.habitat.search.removeCollection") {
		return
	}
	if err := s.SearchConfig.Remove(ctx, org, collection); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
}

func nsidStrings(nsids []syntax.NSID) []string {
	out := make([]string, len(nsids))
	for i, n := range nsids {
		out[i] = n.String()
	}
	return out
}
