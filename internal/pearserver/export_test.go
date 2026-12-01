package pearserver

// SpaceStore is the store the space handlers serve from, for tests outside
// the package to wrap.
type SpaceStore = spaceStore

// SetSpaceStore makes the space handlers serve from store, so a test can
// interpose on the calls they make.
func (p *PearServer) SetSpaceStore(store SpaceStore) {
	p.spacesStore = store
}
