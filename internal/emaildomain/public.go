package emaildomain

import (
	"slices"
	"strings"
)

// publicDomains are email providers anyone can get an address at.
var publicDomains = []string{
	"aol.com",
	"fastmail.com",
	"gmail.com",
	"gmx.com",
	"gmx.de",
	"gmx.net",
	"googlemail.com",
	"hey.com",
	"hotmail.com",
	"icloud.com",
	"live.com",
	"mac.com",
	"mail.com",
	"me.com",
	"msn.com",
	"outlook.com",
	"pm.me",
	"proton.me",
	"protonmail.com",
	"yahoo.com",
	"yandex.com",
	"ymail.com",
	"zoho.com",
}

// IsPublicDomain reports whether domain belongs to an email provider anyone
// can get an address at. No org may claim one: everyone with an address there
// would join it.
func IsPublicDomain(domain string) bool {
	return slices.Contains(publicDomains, strings.ToLower(domain))
}
