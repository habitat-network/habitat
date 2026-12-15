package bridge_test

import (
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/source"
)

// The kit's checkpoint surface is what source.RunWindow walks.
var _ source.Checkpointer = (*bridge.KitState)(nil)
