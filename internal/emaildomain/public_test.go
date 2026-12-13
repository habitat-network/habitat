package emaildomain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

func TestIsPublicDomain(t *testing.T) {
	for _, domain := range []string{
		"gmail.com", "GMAIL.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com",
		"msn.com", "yahoo.com", "ymail.com", "icloud.com", "me.com", "mac.com", "aol.com",
		"proton.me", "protonmail.com", "pm.me", "gmx.com", "mail.com", "zoho.com",
		"fastmail.com", "hey.com",
	} {
		require.True(t, emaildomain.IsPublicDomain(domain), domain)
	}
	require.False(t, emaildomain.IsPublicDomain("acme.com"))
	require.False(t, emaildomain.IsPublicDomain("mail.acme.com"))
}
