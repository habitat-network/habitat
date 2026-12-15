package source

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
)

// ErrRepeatedToken is yielded by [Pages] and [EachPage] when the source
// answers a page with the token that fetched it (or the one before): paging
// would never end.
var ErrRepeatedToken = errors.New("source: page token repeated by the source")

// Page is one page of a list. An empty Next ends paging.
type Page[T any] struct {
	Items []T
	Next  string
}

// PageCursor is what a connector saves to resume a list: the token of the
// next page to fetch. Save it with the kit's checkpoint ([Checkpointer])
// only after every item of the pages before it has been handled (the kit
// calls touched, failed or skipped), so a resume neither skips nor repeats a
// page:
//
//	for page, err := range source.EachPage(ctx, cur.Token, fetch) {
//	    ...handle page.Items...
//	    cur = source.PageCursor{Token: page.Next, Done: page.Next == ""}
//	    err = cp.SetCheckpoint(ctx, bridge.FullCrawlPass, scope, cur)
//	}
//
// Done distinguishes a finished list from one that has not started, where
// Token is also empty. A full crawl slice that ends mid-list saves the cursor
// of the page it stopped before and returns; the host resumes it, and the
// connector starts EachPage from the saved Token. The host counts touches up
// to the last [bridge.FullCrawlPass] checkpoint, so save one after each page
// rather than only at the end of the list. If a source's tokens expire, the
// connector must restart the list when the first fetch of a resumed cursor
// fails with the source's "expired cursor" answer; this package cannot tell.
type PageCursor struct {
	Token string `json:"token"`
	Done  bool   `json:"done"`
}

// EachPage fetches pages from the token first (empty for the first page) and
// yields them one at a time, so the connector can save a [PageCursor] after
// each. It stops on the first error, yielding it once, and on a repeated
// token. An empty page with a Next token does not end paging.
func EachPage[T any](
	ctx context.Context,
	first string,
	fetch func(ctx context.Context, token string) (Page[T], error),
) iter.Seq2[Page[T], error] {
	return func(yield func(Page[T], error) bool) {
		token, prev := first, ""
		for {
			if err := ctx.Err(); err != nil {
				yield(Page[T]{}, err)
				return
			}
			page, err := fetch(ctx, token)
			if err != nil {
				yield(Page[T]{}, err)
				return
			}
			if page.Next != "" && (page.Next == token || page.Next == prev) {
				// The page's items are still good, but paging cannot go on.
				if !yield(Page[T]{Items: page.Items}, nil) {
					return
				}
				yield(Page[T]{}, ErrRepeatedToken)
				return
			}
			if !yield(page, nil) {
				return
			}
			if page.Next == "" {
				return
			}
			prev, token = token, page.Next
		}
	}
}

// Pages yields every item of a list, page after page. It stops on the first
// error, yielding it once. A token the source repeats is [ErrRepeatedToken],
// not a loop. Use [EachPage] when the connector needs to checkpoint between
// pages.
func Pages[T any](
	ctx context.Context,
	first string,
	fetch func(ctx context.Context, token string) (Page[T], error),
) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for page, err := range EachPage(ctx, first, fetch) {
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
