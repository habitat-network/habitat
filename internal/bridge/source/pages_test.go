package source

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeFeed serves pages by token and records every token it was asked for.
type fakeFeed struct {
	pages map[string]Page[int]
	seen  []string
	err   map[string]error
}

func (f *fakeFeed) fetch(_ context.Context, token string) (Page[int], error) {
	f.seen = append(f.seen, token)
	if err := f.err[token]; err != nil {
		return Page[int]{}, err
	}
	return f.pages[token], nil
}

func TestPagesFollowsTokens(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{
		"":  {Items: []int{1, 2}, Next: "b"},
		"b": {Items: []int{3}, Next: "c"},
		"c": {Items: nil, Next: "d"}, // an empty page does not end paging
		"d": {Items: []int{4}},
	}}
	var got []int
	for v, err := range Pages(t.Context(), "", f.fetch) {
		require.NoError(t, err)
		got = append(got, v)
	}
	require.Equal(t, []int{1, 2, 3, 4}, got)
	require.Equal(t, []string{"", "b", "c", "d"}, f.seen)
}

func TestPagesStopsOnError(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeFeed{
		pages: map[string]Page[int]{"": {Items: []int{1}, Next: "b"}},
		err:   map[string]error{"b": boom},
	}
	var got []int
	var errs []error
	for v, err := range Pages(t.Context(), "", f.fetch) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		got = append(got, v)
	}
	require.Equal(t, []int{1}, got)
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], boom)
	require.Equal(t, []string{"", "b"}, f.seen)
}

func TestPagesDetectsRepeatedToken(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{
		"":  {Items: []int{1}, Next: "b"},
		"b": {Items: []int{2}, Next: "b"},
	}}
	var errs []error
	for _, err := range Pages(t.Context(), "", f.fetch) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], ErrRepeatedToken)
	require.Len(t, f.seen, 2, "the repeated token is not fetched")
}

func TestPagesRepeatOfFirstTokenIsError(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{"x": {Items: []int{1}, Next: "x"}}}
	var errs []error
	for _, err := range Pages(t.Context(), "x", f.fetch) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], ErrRepeatedToken)
}

func TestPagesStopsWhenConsumerBreaks(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{
		"":  {Items: []int{1, 2}, Next: "b"},
		"b": {Items: []int{3}},
	}}
	for range Pages(t.Context(), "", f.fetch) {
		break
	}
	require.Equal(t, []string{""}, f.seen)
}

func TestPagesHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := &fakeFeed{pages: map[string]Page[int]{"": {Items: []int{1}}}}
	var errs []error
	for _, err := range Pages(ctx, "", f.fetch) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], context.Canceled)
	require.Empty(t, f.seen)
}

func TestTokenRoundTrip(t *testing.T) {
	type state struct {
		Cursor string `json:"cursor"`
		Offset int    `json:"offset"`
	}
	tok, err := EncodeToken(state{Cursor: "a+b/c?=", Offset: 7})
	require.NoError(t, err)
	require.NotContains(t, tok, "=")
	require.NotContains(t, tok, "+")
	require.NotContains(t, tok, "/")
	var out state
	require.NoError(t, DecodeToken(tok, &out))
	require.Equal(t, state{Cursor: "a+b/c?=", Offset: 7}, out)
}

func TestDecodeTokenRejectsGarbage(t *testing.T) {
	var out struct{ A int }
	require.Error(t, DecodeToken("!!!not base64", &out))
	require.Error(t, DecodeToken("", &out))
}

// A connector saves the token of the page after the one it finished, so a
// resume neither skips nor repeats a page.
func TestResumeFromSavedCursorSkipsNoPageAndRepeatsNone(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{
		"":  {Items: []int{1}, Next: "b"},
		"b": {Items: []int{2}, Next: "c"},
		"c": {Items: []int{3}},
	}}
	var cur PageCursor
	var first []int
	for page, err := range EachPage(t.Context(), cur.Token, f.fetch) {
		require.NoError(t, err)
		first = append(first, page.Items...)
		cur = PageCursor{Token: page.Next, Done: page.Next == ""}
		if len(first) == 2 { // slice ends after page "b"
			break
		}
	}
	require.Equal(t, []int{1, 2}, first)
	require.Equal(t, PageCursor{Token: "c"}, cur)
	require.False(t, cur.Done)

	f.seen = nil
	var rest []int
	for page, err := range EachPage(t.Context(), cur.Token, f.fetch) {
		require.NoError(t, err)
		rest = append(rest, page.Items...)
		cur = PageCursor{Token: page.Next, Done: page.Next == ""}
	}
	require.Equal(t, []int{3}, rest)
	require.Equal(t, []string{"c"}, f.seen)
	require.True(t, cur.Done)
}

// saveLoop mimics the documented connector loop: check the error, then save
// the cursor. It reports every cursor saved.
func saveLoop(t *testing.T, f *fakeFeed, opts ...PageOption) (saved []PageCursor, err error) {
	t.Helper()
	for page, e := range EachPage(t.Context(), "", f.fetch, opts...) {
		if e != nil {
			return saved, e
		}
		saved = append(saved, page.Cursor())
	}
	return saved, nil
}

func requireNeverDone(t *testing.T, saved []PageCursor) {
	t.Helper()
	for _, c := range saved {
		require.False(t, c.Done, "list marked complete: %+v", c)
	}
}

func TestPagesDetectsLongerCycle(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{
		"":  {Items: []int{1}, Next: "a"},
		"a": {Items: []int{2}, Next: "b"},
		"b": {Items: []int{3}, Next: "c"},
		"c": {Items: []int{4}, Next: "a"},
	}}
	saved, err := saveLoop(t, f)
	require.ErrorIs(t, err, ErrRepeatedToken)
	requireNeverDone(t, saved)
	require.LessOrEqual(t, len(f.seen), 4)
}

func TestPagesCapStopsEndlessFeed(t *testing.T) {
	n := 0
	fetch := func(context.Context, string) (Page[int], error) {
		n++
		return Page[int]{
			Items: []int{n},
			Next: "t" + string(
				rune('a'+n%26),
			) + string(
				rune('A'+n/26%26),
			) + string(
				rune('0'+n/676),
			),
		}, nil
	}
	var saved []PageCursor
	var gotErr error
	for page, err := range EachPage(t.Context(), "", fetch, WithMaxPages(50)) {
		if err != nil {
			gotErr = err
			break
		}
		saved = append(saved, page.Cursor())
	}
	require.ErrorIs(t, gotErr, ErrTooManyPages)
	require.Len(t, saved, 50)
	require.Equal(t, 50, n)
	requireNeverDone(t, saved)
}

func TestPagesDefaultCapApplies(t *testing.T) {
	n := 0
	fetch := func(context.Context, string) (Page[int], error) {
		n++
		tok, _ := EncodeToken(n)
		return Page[int]{Next: tok}, nil
	}
	var gotErr error
	for _, err := range EachPage(t.Context(), "", fetch) {
		if err != nil {
			gotErr = err
		}
	}
	require.ErrorIs(t, gotErr, ErrTooManyPages)
	require.Equal(t, DefaultMaxPages, n)
}

func TestPagesNeverSaveDoneAfterRepeatOrFetchError(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]*fakeFeed{
		"self repeat": {
			pages: map[string]Page[int]{"": {Items: []int{1}, Next: "b"}, "b": {Next: "b"}},
		},
		"fetch error": {
			pages: map[string]Page[int]{"": {Items: []int{1}, Next: "b"}},
			err:   map[string]error{"b": boom},
		},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			saved, err := saveLoop(t, f)
			require.Error(t, err)
			requireNeverDone(t, saved)
		})
	}
}

// A connector that ignores the iterator error and saves page.Cursor() of the
// zero page still never saves Done.
func TestErrorYieldIsNeverFinal(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{"": {Next: "b"}, "b": {Next: "b"}}}
	for page := range EachPage(t.Context(), "", f.fetch) {
		require.False(t, page.Cursor().Done)
	}
}

func TestLastPageIsDone(t *testing.T) {
	f := &fakeFeed{
		pages: map[string]Page[int]{"": {Items: []int{1}, Next: "b"}, "b": {Items: []int{2}}},
	}
	saved, err := saveLoop(t, f)
	require.NoError(t, err)
	require.Equal(t, []PageCursor{{Token: "b", Pages: 1}, {Done: true, Pages: 2}}, saved)
}

func TestSeenSetIsBounded(t *testing.T) {
	// Past the seen-set cap tokens are no longer remembered, but a cycle is
	// still stopped by MaxPages.
	n := 0
	fetch := func(context.Context, string) (Page[int], error) {
		n++
		if n <= maxSeen+10 {
			tok, _ := EncodeToken(n)
			return Page[int]{Next: tok}, nil
		}
		return Page[int]{Next: "loop"}, nil
	}
	var gotErr error
	for _, err := range EachPage(t.Context(), "", fetch, WithMaxPages(maxSeen+100)) {
		if err != nil {
			gotErr = err
		}
	}
	require.Error(t, gotErr)
}

func TestEmptyListYieldsOneLastPage(t *testing.T) {
	f := &fakeFeed{pages: map[string]Page[int]{"": {}}}
	var pages []Page[int]
	for page, err := range EachPage(t.Context(), "", f.fetch) {
		require.NoError(t, err)
		pages = append(pages, page)
	}
	require.Len(t, pages, 1)
	require.True(t, pages[0].Last)
	require.True(t, pages[0].Cursor().Done)
}

// The page cap is per crawl: a connector that resumes from a saved cursor
// continues the count, so a feed whose loop is longer than one slice's pages
// still ends.
func TestPageCapSpansResumes(t *testing.T) {
	n := 0
	fetch := func(context.Context, string) (Page[int], error) {
		n++
		tok, _ := EncodeToken(n)
		return Page[int]{Next: tok}, nil
	}
	var cur PageCursor
	var gotErr error
	slices := 0
	for gotErr == nil && slices < 100 {
		slices++
		seen := 0
		for page, err := range EachPage(t.Context(), cur.Token, fetch, WithMaxPages(10), WithPagesSoFar(cur.Pages)) {
			if err != nil {
				gotErr = err
				break
			}
			cur = page.Cursor()
			seen++
			if seen == 4 { // the slice ends after 4 pages
				break
			}
		}
	}
	require.ErrorIs(t, gotErr, ErrTooManyPages)
	require.Equal(t, 10, n)
	require.Equal(t, 10, cur.Pages)
}
