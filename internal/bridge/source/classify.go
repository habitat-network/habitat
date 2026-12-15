package source

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// Outcome is what the requester should do with a response.
type Outcome int

const (
	// Success: the response is the answer.
	Success Outcome = iota
	// Retry: a transient failure; back off and ask again.
	Retry
	// Ignore: an expected non-success the caller handles (a 404 for a
	// deleted item); the response is returned.
	Ignore
	// Fail: an error that retrying will not fix.
	Fail
	// RateLimited: the source asked us to slow down; back off and retry.
	RateLimited
	// ConfigFailure: someone must fix the connection (a 403: scope revoked).
	ConfigFailure
	// CredentialsFailure: the source rejected the credentials (a 401).
	CredentialsFailure
)

func (o Outcome) String() string {
	switch o {
	case Success:
		return "success"
	case Retry:
		return "retry"
	case Ignore:
		return "ignore"
	case Fail:
		return "fail"
	case RateLimited:
		return "rate_limited"
	case ConfigFailure:
		return "config_failure"
	case CredentialsFailure:
		return "credentials_failure"
	default:
		return fmt.Sprintf("outcome(%d)", int(o))
	}
}

// Rule matches a response. Every set field must match; Name is required.
type Rule struct {
	Name   string
	Status []int  // empty matches any
	Header string // header present (and non-empty)
	// Body, when set, must return true, e.g. Slack's ok:false with error
	// "ratelimited".
	Body    func(body []byte) bool
	Outcome Outcome
}

func (r Rule) matches(resp *http.Response, body []byte) bool {
	if len(r.Status) > 0 && !slices.Contains(r.Status, resp.StatusCode) {
		return false
	}
	if r.Header != "" && resp.Header.Get(r.Header) == "" {
		return false
	}
	if r.Body != nil && !r.Body(body) {
		return false
	}
	return true
}

// Classifier maps a response to a [Decision] with an ordered list of rules.
type Classifier struct{ rules []Rule }

// NewClassifier validates and keeps rules. A rule needs a Name, and an
// Ignore rule needs a Status or Body so it cannot swallow everything.
func NewClassifier(rules ...Rule) (*Classifier, error) {
	for i, r := range rules {
		if r.Name == "" {
			return nil, fmt.Errorf("source: rule %d has no name", i)
		}
		if r.Outcome == Ignore && len(r.Status) == 0 && r.Body == nil {
			return nil, fmt.Errorf(
				"source: ignore rule %q needs a status or body predicate",
				r.Name,
			)
		}
	}
	if len(rules) == 0 {
		return nil, errors.New("source: classifier needs at least one rule")
	}
	return &Classifier{rules: slices.Clone(rules)}, nil
}

// DefaultRules: 2xx success, 429 rate limited, 408 and 5xx retry, 401
// credentials rejected, 403 config failure. Put source-specific rules before
// them.
func DefaultRules() []Rule {
	return []Rule{
		{Name: "success", Status: statusRange(200, 299), Outcome: Success},
		{Name: "rate-limited", Status: []int{http.StatusTooManyRequests}, Outcome: RateLimited},
		{
			Name:    "retryable",
			Status:  append([]int{http.StatusRequestTimeout}, statusRange(500, 599)...),
			Outcome: Retry,
		},
		{Name: "unauthorized", Status: []int{http.StatusUnauthorized}, Outcome: CredentialsFailure},
		{Name: "forbidden", Status: []int{http.StatusForbidden}, Outcome: ConfigFailure},
	}
}

func statusRange(lo, hi int) []int {
	out := make([]int, 0, hi-lo+1)
	for s := lo; s <= hi; s++ {
		out = append(out, s)
	}
	return out
}

// Decision is a classification: the outcome and the name of the rule that
// produced it.
type Decision struct {
	Outcome Outcome
	Rule    string
}

// Classify returns the first matching rule's decision, or {Fail, "unmatched"}.
func (c *Classifier) Classify(resp *http.Response, body []byte) Decision {
	for _, r := range c.rules {
		if r.matches(resp, body) {
			return Decision{Outcome: r.Outcome, Rule: r.Name}
		}
	}
	return Decision{Outcome: Fail, Rule: "unmatched"}
}
