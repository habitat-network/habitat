package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func TestAllowPrivateNetworks(t *testing.T) {
	// pear's own definitions of the two flags, without its required ones.
	var flags []cli.Flag
	for _, f := range getFlags() {
		if name := f.Names()[0]; name == fDebug || name == fAllowPrivateNets {
			flags = append(flags, f)
		}
	}
	require.Len(t, flags, 2)

	for _, tc := range []struct {
		name    string
		args    []string
		allowed bool
		err     error
	}{
		{name: "unset", args: nil},
		{name: "debug only", args: []string{"--debug"}},
		{name: "debug mode", args: []string{"--debug", "--allow_private_networks"}, allowed: true},
		{name: "without debug", args: []string{"--allow_private_networks"}, err: errPrivateNetsNeedDebug},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var allowed bool
			var err error
			cmd := &cli.Command{
				Flags: flags,
				Action: func(_ context.Context, cmd *cli.Command) error {
					allowed, err = allowPrivateNetworks(cmd)
					return nil
				},
			}
			require.NoError(t, cmd.Run(t.Context(), append([]string{"pear"}, tc.args...)))
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, tc.allowed, allowed)
		})
	}
}
