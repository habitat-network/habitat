package main

import (
	"context"
	"errors"

	"github.com/urfave/cli/v3"

	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/search"
)

// reindexCommand rebuilds the search index with this pear's search settings
// and swaps it in. Run it after a deploy that changes the settings or the
// embedder. A run stopped part way resumes where it left off when run again.
// Never run two at once: one can delete the other's build.
func reindexCommand() *cli.Command {
	return &cli.Command{
		Name:   "reindex",
		Usage:  "Rebuild the search index with this pear's search settings and switch searches to it",
		Action: withTaskServices(reindex),
	}
}

func reindex(ctx context.Context, _ *cli.Command, s *services.Services) error {
	cfg := s.Config.Search
	if cfg.URL == "" {
		return errors.New("search is off: set --meilisearch_url")
	}
	r := search.NewReindexer(
		cfg.URL,
		cfg.APIKey,
		cfg.Index,
		search.WithReindexIndexOptions(cfg.IndexOptions()...),
		search.WithReindexIndexerOptions(search.WithBlobs(s.BlobStore)),
	)
	return r.Reindex(ctx, s.SpacesStore, s.SearchAccess())
}
