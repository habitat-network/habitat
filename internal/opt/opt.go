// Package opt converts between plain values and the pointer fields indigo's
// lexgen generates for optional lexicon properties.
package opt

// String returns nil for "", so an omitempty field stays omitted.
func String(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// NonZero returns nil for the zero value of T, so an omitempty field stays
// omitted.
func NonZero[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// Val returns *p, or the zero value of T when p is nil.
func Val[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
