package atgrp_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func TestConfigGrants(t *testing.T) {
	read := []habitat_syntax.Access{habitat_syntax.AccessRead}
	readWrite := []habitat_syntax.Access{
		habitat_syntax.AccessRead,
		habitat_syntax.AccessCreate, habitat_syntax.AccessUpdate, habitat_syntax.AccessDelete,
	}
	byRole := []spacepolicy.Grant{
		{Subject: spacepolicy.RoleSubject{Group: group, Role: "member"}, Access: read},
		{Subject: spacepolicy.RoleSubject{Group: group, Role: "admin"}, Access: readWrite},
	}
	const roleGrants = `"grants":[{"role":"member","read":true},
		{"role":"admin","read":true,"write":true},{"role":"idle"}]`
	tests := []struct {
		name   string
		policy string
		want   []spacepolicy.Grant
	}{
		{"roles", `{"$type":"org.atgrp.policy",` + roleGrants + `}`, byRole},
		{
			"public read",
			`{"$type":"org.atgrp.policy","publicRead":true,` + roleGrants + `}`,
			append(byRole, spacepolicy.Grant{Subject: spacepolicy.PublicSubject{}, Access: read}),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := atgrp.New(roles).Parse(json.RawMessage(tt.policy))
			require.NoError(t, err)
			grants, err := cfg.Grants(t.Context(), space)
			require.NoError(t, err)
			require.Equal(t, tt.want, grants)
		})
	}
}
