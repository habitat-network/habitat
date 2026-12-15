package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
)

// Each failure to complete or confirm a link has its own page text.
func TestLinkFailurePages(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		says   string
	}{
		{bridge.ErrLinkFlowNotFound, http.StatusBadRequest, "expired"},
		{fmt.Errorf("%w: whoami", bridge.ErrLinkFailed), http.StatusBadRequest, "couldn't tell"},
		{bridge.ErrConnectionDisabled, http.StatusBadRequest, "turned off"},
		{bridge.ErrConnectionNotFound, http.StatusBadRequest, "removed"},
		{bridge.ErrNotMember, http.StatusBadRequest, "no longer in the organization"},
		{bridge.ErrLinkingNotSupported, http.StatusBadRequest, "can't link"},
		{fmt.Errorf("%w: x", bridge.ErrUnknownSource), http.StatusBadRequest, "can't link"},
		{errors.New("database down"), http.StatusInternalServerError, "went wrong"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			status, message := linkFailure(t.Context(), tc.err)
			require.Equal(t, tc.status, status)
			require.Contains(t, message, tc.says)
		})
	}
}

// Each error of the account-link methods has its own XRPC error.
func TestBridgeLinkErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		name   string
	}{
		{bridge.ErrConnectionNotFound, http.StatusBadRequest, "ConnectionNotFound"},
		{bridge.ErrConnectionDisabled, http.StatusBadRequest, "ConnectionDisabled"},
		{bridge.ErrLinkingNotSupported, http.StatusBadRequest, "LinkingNotSupported"},
		{fmt.Errorf("%w: x", bridge.ErrUnknownSource), http.StatusBadRequest, "LinkingNotSupported"},
		{fmt.Errorf("%w: secret detail", bridge.ErrLinkFailed), http.StatusBadRequest, "LinkFailed"},
		{bridge.ErrNotLinked, http.StatusBadRequest, "NotLinked"},
		{bridge.ErrNotMember, http.StatusUnauthorized, "Unauthorized"},
		{errors.New("database down"), http.StatusInternalServerError, "ServerError"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeBridgeLinkError(t.Context(), rec, tc.err)
			require.Equal(t, tc.status, rec.Code)
			var body struct {
				Error   string `json:"error"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, tc.name, body.Error)
			require.NotContains(t, body.Message, "secret detail")
		})
	}
}
