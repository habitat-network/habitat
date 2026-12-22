package oauthserver

import (
	"fmt"

	"go.laravel.com/web"
)

// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string

// browserKey is the session key holding the browser's ID.
const browserKey = "browser"

// browserOf returns the session's browser ID, creating it on first use.
func browserOf(r *web.Request) (BrowserID, error) {
	if id, ok := r.Session().Value[BrowserID](browserKey); ok && id != "" {
		return id, nil
	}
	token, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate browser id: %w", err)
	}
	id := BrowserID(token)
	r.Session().Put(browserKey, id)
	return id, nil
}
