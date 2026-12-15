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
