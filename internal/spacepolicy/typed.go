package spacepolicy

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// MarshalTyped encodes the policy object v with $type set to typ. indigo's
// lexgen only gives a $type field to objects that some union in the same
// lexicon set names, and policies are members of an open union.
func MarshalTyped(typ syntax.NSID, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(body) < 2 || body[0] != '{' {
		return nil, fmt.Errorf("policy %s is not an object", typ)
	}
	var probe struct {
		Type *string `json:"$type"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, err
	}
	if probe.Type != nil {
		return nil, fmt.Errorf("policy %s already has a $type", typ)
	}
	typeField, err := json.Marshal(typ.String())
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(`{"$type":`)
	out.Write(typeField)
	if rest := bytes.TrimSpace(body[1:]); len(rest) > 1 {
		out.WriteByte(',')
	}
	out.Write(body[1:])
	return out.Bytes(), nil
}
