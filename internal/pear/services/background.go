package services

import "context"

// Background returns the loops that run beside pear's HTTP server.
func (s *Services) Background() []func(context.Context) error {
	loops := []func(context.Context) error{
		// Works pear's durable background jobs, such as telling the
		// authorities of spaces hosted elsewhere about writes to repos kept
		// here.
		s.Jobs.Run,
		// Wakes subscribe streams when another pear instance numbers events.
		func(ctx context.Context) error { return s.SpacesStore.Events().Run(ctx, s.ListenPool) },
	}
	if s.SearchIndexer != nil {
		loops = append(loops, func(ctx context.Context) error {
			return s.SearchIndexer.Run(ctx, s.SpacesStore, s.SearchAccess())
		})
	}
	return loops
}
