package httpx

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// QueryInt reads the optional integer query parameter name, 0 when absent.
// It writes an InvalidRequest and returns false when the value isn't an
// integer.
func QueryInt(
	ctx context.Context,
	w http.ResponseWriter,
	q url.Values,
	name string,
) (int64, bool) {
	raw := q.Get(name)
	if raw == "" {
		return 0, true
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		WriteInvalidRequest(ctx, w, "invalid "+name, err)
		return 0, false
	}
	return v, true
}

// QueryBool reads the optional boolean query parameter name, false when
// absent. It writes an InvalidRequest and returns false when the value isn't
// a boolean.
func QueryBool(
	ctx context.Context,
	w http.ResponseWriter,
	q url.Values,
	name string,
) (v bool, ok bool) {
	raw := q.Get(name)
	if raw == "" {
		return false, true
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		WriteInvalidRequest(ctx, w, "invalid "+name, err)
		return false, false
	}
	return v, true
}
