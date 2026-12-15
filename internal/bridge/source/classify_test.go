package source

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func resp(status int, hdr ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(hdr); i += 2 {
		h.Set(hdr[i], hdr[i+1])
	}
	return &http.Response{StatusCode: status, Header: h}
}

func slackRule() Rule {
	return Rule{
		Name: "slack-ratelimited",
		Body: func(b []byte) bool {
			return string(b) == `{"ok":false,"error":"ratelimited"}`
		},
		Outcome: RateLimited,
	}
}

//nolint:bodyclose // synthetic responses have no body
func TestClassifierFirstMatchWins(t *testing.T) {
	c, err := NewClassifier(
		Rule{Name: "first", Status: []int{404}, Outcome: Ignore},
		Rule{Name: "second", Status: []int{404}, Outcome: Fail},
	)
	require.NoError(t, err)
	require.Equal(t, Decision{Ignore, "first"}, c.Classify(resp(404), nil))
}

//nolint:bodyclose // synthetic responses have no body
func TestClassifierUnmatchedFails(t *testing.T) {
	c, err := NewClassifier(Rule{Name: "ok", Status: []int{200}, Outcome: Success})
	require.NoError(t, err)
	require.Equal(t, Decision{Fail, "unmatched"}, c.Classify(resp(418), nil))
}

//nolint:bodyclose // synthetic responses have no body
func TestClassifierBodyPredicate(t *testing.T) {
	c, err := NewClassifier(append([]Rule{slackRule()}, DefaultRules()...)...)
	require.NoError(t, err)
	require.Equal(
		t,
		RateLimited,
		c.Classify(resp(200), []byte(`{"ok":false,"error":"ratelimited"}`)).Outcome,
	)
	require.Equal(t, Success, c.Classify(resp(200), []byte(`{"ok":true}`)).Outcome)
}

//nolint:bodyclose // synthetic responses have no body
func TestClassifierHeaderAndDefaults(t *testing.T) {
	c, err := NewClassifier(append([]Rule{
		{Name: "quota", Header: "X-Quota-Exhausted", Outcome: RateLimited},
	}, DefaultRules()...)...)
	require.NoError(t, err)
	require.Equal(t, "quota", c.Classify(resp(200, "X-Quota-Exhausted", "1"), nil).Rule)
	for status, want := range map[int]Outcome{
		200: Success, 204: Success, 429: RateLimited, 408: Retry, 500: Retry, 503: Retry,
		401: CredentialsFailure, 403: ConfigFailure, 404: Fail,
	} {
		require.Equal(t, want, c.Classify(resp(status), nil).Outcome, "status %d", status)
	}
}

func TestNewClassifierRejectsUnnamedAndBlanketIgnore(t *testing.T) {
	_, err := NewClassifier(Rule{Status: []int{200}, Outcome: Success})
	require.Error(t, err)
	_, err = NewClassifier(Rule{Name: "all", Outcome: Ignore})
	require.Error(t, err)
	_, err = NewClassifier()
	require.Error(t, err)
	_, err = NewClassifier(Rule{Name: "gone", Status: []int{404}, Outcome: Ignore})
	require.NoError(t, err)
}

func TestOutcomeString(t *testing.T) {
	for o := Success; o <= CredentialsFailure; o++ {
		require.NotContains(t, o.String(), "outcome(")
	}
	require.Contains(t, Outcome(99).String(), "outcome(")
}
