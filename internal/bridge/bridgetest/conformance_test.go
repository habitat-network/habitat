package bridgetest

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
)

// fakeHarness drives the fake connector, or one of its flawed variants,
// through the conformance suite.
type fakeHarness struct {
	src       *Source
	connector bridge.Connector
}

func newFakeHarness(*testing.T) Harness { return newFlawedHarness(flawNone) }

func newFlawedHarness(f flaw) *fakeHarness {
	src := NewSource()
	return &fakeHarness{src: src, connector: &fakeConnector{src: src, flaw: f}}
}

// newIncrementalHarness drives the fake connector with an incremental crawl.
func newIncrementalHarness() *fakeHarness {
	src := NewSource()
	return &fakeHarness{src: src, connector: incrementalConnector{&fakeConnector{src: src}}}
}

func (h *fakeHarness) Connector() bridge.Connector  { return h.connector }
func (h *fakeHarness) SpaceFor(scope string) string { return scope }
func (h *fakeHarness) ItemFor(item string) string   { return item }

func (h *fakeHarness) AddScope(id string, orgWide bool, memberEmails ...string) {
	h.src.AddRoom(id, "Room "+id, orgWide, memberEmails...)
}

func (h *fakeHarness) SetScopeMembers(id string, memberEmails ...string) {
	h.src.SetMembers(id, memberEmails...)
}

func (h *fakeHarness) AddAccount(email string) { h.src.AddAccount(email) }

func (h *fakeHarness) BreakScopePermissions(id string, broken bool) {
	h.src.FailPermissions(id, broken)
}

func (h *fakeHarness) BreakScopeListing(id string, broken bool) { h.src.FailListing(id, broken) }
func (h *fakeHarness) RemoveScope(id string)                    { h.src.RemoveRoom(id) }

func (h *fakeHarness) AddItem(
	scope, id string,
) {
	h.src.AddItem(scope, id, "text of "+id)
}
func (h *fakeHarness) BreakItem(id string, broken bool) { h.src.FailItem(id, broken) }
func (h *fakeHarness) MoveItem(id, toScope string)      { h.src.MoveItem(id, toScope) }

func (h *fakeHarness) CutRunsShort(short bool) {
	if short {
		h.src.FailFraction(0.5)
	} else {
		h.src.FailFraction(0)
	}
}

func TestFakeConnectorConforms(t *testing.T) {
	RunConformance(t, newFakeHarness)
}

// TestIncrementalFakeConnectorSlices runs the subtests about content passes
// that stop and resume against the fake connector with an incremental crawl,
// which the reference fake lacks: ResumesFromAnyStop then cuts the
// incremental crawl too.
func TestIncrementalFakeConnectorSlices(t *testing.T) {
	for _, st := range Subtests() {
		if st.Name != "ResumesFromAnyStop" && st.Name != "AccessNotStarvedByContent" {
			continue
		}
		t.Run(st.Name, func(t *testing.T) {
			st.Run(NewSuite(t, t, newIncrementalHarness()))
		})
	}
}

// recordingTB is a testing.TB whose failures are recorded instead of
// failing the test. FailNow and SkipNow end the goroutine, as testing's do:
// run the code under it with runRecorded.
type recordingTB struct {
	testing.TB // the real test: context, cleanup and logging

	mu         sync.Mutex
	failed     bool
	skipped    bool
	skipReason string
	msgs       []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fail() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
}

func (r *recordingTB) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *recordingTB) Error(args ...any) { r.record(fmt.Sprint(args...)) }

func (r *recordingTB) Errorf(format string, args ...any) { r.record(fmt.Sprintf(format, args...)) }

func (r *recordingTB) record(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.msgs = append(r.msgs, msg)
}

func (r *recordingTB) FailNow() {
	r.Fail()
	runtime.Goexit()
}

func (r *recordingTB) Fatal(args ...any) {
	r.Error(args...)
	r.FailNow()
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	r.FailNow()
}

func (r *recordingTB) SkipNow() { r.skip("") }

func (r *recordingTB) Skip(args ...any) { r.skip(fmt.Sprint(args...)) }

func (r *recordingTB) Skipf(format string, args ...any) { r.skip(fmt.Sprintf(format, args...)) }

func (r *recordingTB) skip(reason string) {
	r.mu.Lock()
	r.skipped, r.skipReason = true, reason
	r.mu.Unlock()
	runtime.Goexit()
}

func (r *recordingTB) Skipped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.skipped
}

// runRecorded runs fn in its own goroutine, so that FailNow can end it, and
// waits for it.
func runRecorded(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	<-done
}

func TestConformanceCatchesBadConnectors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flaw    flaw
		subtest string
		// says is part of the failure the subtest must report.
		says string
	}{
		{"writes records before the policy", flawContentFirst,
			"PolicyBeforeContent", "policy before content"},
		{"adds before it removes", flawWidenFirst,
			"NarrowFirst", "narrow first"},
		{"keeps members when permissions fail", flawTrustMembers,
			"BrokenPermissionsDoNotWiden", "broken permissions must not widen"},
		{"replaces a space in a partial pass", flawMoveWhenPartial,
			"PartialRunNeverWidens", "a partial run deletes"},
		{"counts an access sync with unreadable permissions as whole", flawAccessAlwaysWhole,
			"AccessPartialNotFresh", "is not fresh"},
		{"ignores identity changes", flawIgnoreIdentity,
			"LinkGrantsWithoutSync", "grants without waiting for a sync"},
		{"ignores identity changes, mixed case", flawIgnoreIdentity,
			"MixedCaseLinkGrantsWithoutSync", "whatever the case"},
		{"prunes to the end while access waits", flawPruneIgnoresSliceDone,
			"AccessNotStarvedByContent", "the prune ran to its end while an access sync waited"},
		{"crawls to the end while access waits", flawCrawlIgnoresSliceDone,
			"AccessNotStarvedByContent", "the full crawl ran to its end while an access sync waited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := slices.IndexFunc(
				Subtests(),
				func(st Subtest) bool { return st.Name == tc.subtest },
			)
			require.GreaterOrEqual(t, i, 0)
			rec := &recordingTB{TB: t}
			s := NewSuite(t, rec, newFlawedHarness(tc.flaw))
			runRecorded(func() { Subtests()[i].Run(s) })
			require.False(t, rec.Skipped(), "skipped: %s", rec.skipReason)
			require.True(
				t,
				rec.Failed(),
				"%s passed against a connector that %s",
				tc.subtest,
				tc.name,
			)
			require.Contains(t, strings.Join(rec.msgs, "\n"), tc.says)
		})
	}
}
