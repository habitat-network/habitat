package source

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
)

// ErrRepeatedToken is yielded by [Pages] and [EachPage] when the source
// answers with a token it already gave in this run (a loop of any length):
// paging would never end.
var ErrRepeatedToken = errors.New("source: page token repeated by the source")

// ErrTooManyPages is yielded when a list passes the page cap
// ([DefaultMaxPages] or [WithMaxPages]), the backstop against a source that
// never ends and never repeats a token. It is a failure: return it. The host
// hands a plain error to River, which retries the job with backoff until its
// attempts run out and then discards it; the connection is not suspended, and
// the pass runs again when the schedule next finds it due. Never return nil
// for it from a full crawl, which would end the attempt as finished (see the
// package doc).
var ErrTooManyPages = errors.New("source: page cap reached")

const (
	// DefaultMaxPages is the page cap when none is given.
	DefaultMaxPages = 10000
	// maxSeen bounds the set of remembered tokens. Past it new tokens are
	// not remembered, so a loop that first closes after that many pages is
	// caught by the page cap rather than as [ErrRepeatedToken].
	maxSeen = 4096
)

// Page is one page of a list. A fetch function returns Items and Next; an
// empty Next means the source has no more pages. Last is set only by
// [EachPage], on a page whose fetch succeeded and returned no Next.
type Page[T any] struct {
	Items []T
	Next  string
	Last  bool
	// Pages is how many pages this list has yielded, this one included,
	// counting from the crawl's start when [WithPagesSoFar] was given. Set
	// by EachPage.
	Pages int
}

// Cursor is the checkpoint to save once every item of the page is handled.
// It is Done only if the source really ended ([Page.Last]); the zero page
// that accompanies an error is never Done.
func (p Page[T]) Cursor() PageCursor {
	return PageCursor{Token: p.Next, Done: p.Last, Pages: p.Pages}
}

// PageCursor is what a connector saves to resume a list: the token of the
// next page to fetch. Save it with the kit's checkpoint ([Checkpointer])
// only after every item of the pages before it has been handled (the kit
// calls touched, failed or skipped), so a resume neither skips nor repeats a
// page. Check the iterator's error BEFORE saving:
//
//	for page, err := range source.EachPage(ctx, cur.Token, fetch) {
//	    if err != nil { return err }
//	    ...handle page.Items...
//	    cur = page.Cursor()
//	    if err := cp.SetCheckpoint(ctx, bridge.FullCrawlPass, scope, cur); err != nil { return err }
//	}
//
// Done distinguishes a finished list from one that has not started, where
// Token is also empty. It is true only when the source answered a page
// without a next token; a loop, the page cap or a failed fetch never produce
// it, because a list wrongly marked complete is what the sweep deletes. A
// slice of a content pass (a full crawl, an incremental crawl, a prune) that
// ends mid-list, because the kit's SliceDone returned true, saves the cursor
// of the page it stopped before and returns nil; the host runs the next
// slice, and the connector starts EachPage from the saved Token. Save the
// cursor after each page rather than only at the end of the list: the host
// counts a full crawl's touches up to the last [bridge.FullCrawlPass]
// checkpoint, and SliceDone ends a slice early for waiting access work only
// once the run has saved one. Ask SliceDone after saving, between pages. If
// a source's tokens expire, the connector must restart the list when the
// first fetch of a resumed cursor fails with the source's "expired cursor"
// answer; this package cannot tell.
//
// Pages counts the pages of the whole crawl so far. Pass it back as
// [WithPagesSoFar] on resume so the page cap is per crawl, not per slice: a
// source looping through more pages than one slice reads still ends in
// [ErrTooManyPages]. (The seen-set that catches loops is per call and is not
// saved.)
//
// An early nil return from a content pass is safe only if the kit's
// SliceDone returned true; see the package doc.
type PageCursor struct {
	Token string `json:"token"`
	Done  bool   `json:"done"`
	Pages int    `json:"pages,omitempty"`
}

// PageOption tunes [EachPage].
type PageOption func(*pageOpts)

type pageOpts struct{ maxPages, soFar int }

// WithPagesSoFar continues the page count of a resumed list from a saved
// [PageCursor].Pages, so the cap applies to the whole crawl.
func WithPagesSoFar(n int) PageOption { return func(o *pageOpts) { o.soFar = n } }

// WithMaxPages sets the page cap; n <= 0 keeps [DefaultMaxPages].
func WithMaxPages(n int) PageOption { return func(o *pageOpts) { o.maxPages = n } }

func tokenKey(token string) [8]byte {
	h := sha256.Sum256([]byte(token))
	return [8]byte(h[:8])
}

// The page cap ([WithMaxPages]) counts per call unless the connector passes
// [WithPagesSoFar]; the seen-set is always per call.
//
// EachPage fetches pages from the token first (empty for the first page) and
// yields them one at a time, so the connector can save a [PageCursor] after
// each. It stops on the first error, yielding it once with a zero page. A
// token the source gives twice (a loop of any length, remembered for up to
// maxSeen tokens) is [ErrRepeatedToken], and more than the page cap is
// [ErrTooManyPages]; neither yields the offending page, and neither ever
// yields a page that looks final. An empty page with a Next token does not
// end paging.
func EachPage[T any](
	ctx context.Context,
	first string,
	fetch func(ctx context.Context, token string) (Page[T], error),
	opts ...PageOption,
) iter.Seq2[Page[T], error] {
	o := pageOpts{}
	for _, f := range opts {
		f(&o)
	}
	if o.maxPages <= 0 {
		o.maxPages = DefaultMaxPages
	}
	return func(yield func(Page[T], error) bool) {
		seen := map[[8]byte]struct{}{}
		token := first
		if token != "" {
			seen[tokenKey(token)] = struct{}{}
		}
		for n := max(o.soFar, 0); ; n++ {
			if err := ctx.Err(); err != nil {
				yield(Page[T]{}, err)
				return
			}
			if n >= o.maxPages {
				yield(Page[T]{}, ErrTooManyPages)
				return
			}
			page, err := fetch(ctx, token)
			if err != nil {
				yield(Page[T]{}, err)
				return
			}
			if page.Next != "" {
				k := tokenKey(page.Next)
				if _, dup := seen[k]; dup {
					yield(Page[T]{}, ErrRepeatedToken)
					return
				}
				if len(seen) < maxSeen {
					seen[k] = struct{}{}
				}
			}
			page.Last = page.Next == ""
			page.Pages = n + 1
			if !yield(page, nil) || page.Last {
				return
			}
			token = page.Next
		}
	}
}

// Pages yields every item of a list, page after page. It stops on the first
// error, yielding it once. It cannot be resumed, so it is for lists read
// outside content passes (an access sync, Validate) or small enough to read
// again from the start in every slice. Content passes run in slices that may
// end at any page once the run has saved progress, so a long list in one
// must use [EachPage] and save the cursor after each page. Loops and runaway
// lists end as for [EachPage].
func Pages[T any](
	ctx context.Context,
	first string,
	fetch func(ctx context.Context, token string) (Page[T], error),
	opts ...PageOption,
) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for page, err := range EachPage(ctx, first, fetch, opts...) {
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, it := range page.Items {
				if !yield(it, nil) {
					return
				}
			}
		}
	}
}

// EncodeToken encodes v as an opaque page token: unpadded base64url of its
// JSON. All paging state (cursor, offset, the scope being listed) lives in
// the token, so a connector keeps nothing else between pages. Tokens may
// carry source cursors: never log them.
func EncodeToken(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("source: encode page token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// DecodeToken decodes a token made by [EncodeToken] into out. It does not
// echo the token in its errors.
func DecodeToken(token string, out any) error {
	if token == "" {
		return errors.New("source: empty page token")
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return errors.New("source: malformed page token")
	}
	if err := json.Unmarshal(b, out); err != nil {
		return errors.New("source: malformed page token")
	}
	return nil
}
