package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// ErrInvalidSettings is returned (inside a [*ConfigError] with reason
// "invalid-settings") when a connection's config or secrets do not fit the
// connector's [Connector.SettingsSchema]. Its text never contains a secret
// value.
var ErrInvalidSettings = errors.New("bridge: invalid connection settings")

// settingsSchema is a connector's settings schema, compiled.
type settingsSchema struct {
	raw      string
	resolved *jsonschema.Resolved
	// secret is the set of top-level properties marked "writeOnly".
	secret map[string]bool
}

func compileSettings(raw json.RawMessage) (*settingsSchema, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("settings schema: %w", err)
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("settings schema: %w", err)
	}
	c := &settingsSchema{raw: string(raw), resolved: resolved, secret: map[string]bool{}}
	for name, p := range s.Properties {
		if p != nil && p.WriteOnly {
			c.secret[name] = true
		}
	}
	return c, nil
}

// ValidateSettings checks config and secrets against schema, a JSON Schema
// (draft 2020-12) object: the object validated is config merged with
// secrets. A property the schema marks "writeOnly" is a secret and must be in
// secrets, not config; a property in secrets that the schema does not mark
// "writeOnly" is refused, so a secret is never stored in plain config. Nil or
// empty config and secrets are the empty object, and an empty schema accepts
// anything. The error is a [*ConfigError] wrapping [ErrInvalidSettings] and
// never echoes a secret value.
func ValidateSettings(schema json.RawMessage, config, secrets json.RawMessage) error {
	if len(bytes.TrimSpace(schema)) == 0 {
		return nil
	}
	c, err := compileSettings(schema)
	if err != nil {
		return err
	}
	return c.validate(config, secrets)
}

func (c *settingsSchema) validate(config, secrets json.RawMessage) error {
	cfg, err := settingsObject("config", config)
	if err != nil {
		return err
	}
	sec, err := settingsObject("credentials", secrets)
	if err != nil {
		return err
	}
	var bad []string
	for _, name := range sortedKeys(cfg) {
		if c.secret[name] {
			bad = append(bad, fmt.Sprintf("%q is a secret and must not be in config", name))
		}
	}
	for _, name := range sortedKeys(sec) {
		if !c.secret[name] {
			bad = append(
				bad,
				fmt.Sprintf("%q is not a secret setting and must not be in credentials", name),
			)
		}
	}
	if len(bad) > 0 {
		return invalidSettings(strings.Join(bad, "; "))
	}
	merged := make(map[string]any, len(cfg)+len(sec))
	for k, v := range cfg {
		merged[k] = v
	}
	for k, v := range sec {
		merged[k] = v
	}
	if err := c.resolved.Validate(merged); err != nil {
		return invalidSettings(redact(err.Error(), sec))
	}
	return nil
}

func invalidSettings(msg string) error {
	return &ConfigError{
		Reason: "invalid-settings",
		Remedy: "Correct the connection's settings.",
		Err:    fmt.Errorf("%w: %s", ErrInvalidSettings, msg),
	}
}

// settingsObject decodes raw as a JSON object; nil, empty and null are {}.
func settingsObject(what string, raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, invalidSettings(what + " are not valid JSON")
	}
	switch m := v.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		return m, nil
	}
	return nil, invalidSettings(what + " must be a JSON object")
}

// redact removes every secret value from msg, in the text the validator
// would print it and as JSON.
func redact(msg string, secrets map[string]any) string {
	var vals []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case string:
			vals = append(vals, x)
		}
		if b, err := json.Marshal(v); err == nil {
			vals = append(vals, string(b))
		}
		vals = append(vals, fmt.Sprint(v))
	}
	for _, v := range secrets {
		walk(v)
	}
	// Longest first, so a value containing another is removed whole.
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "[redacted]")
		}
	}
	return msg
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// settingsCache compiles each source's schema once.
type settingsCache struct {
	mu sync.Mutex
	m  map[string]*settingsSchema
}

// get returns the compiled form of raw for source, recompiling only when the
// connector's schema changed.
func (sc *settingsCache) get(source string, raw json.RawMessage) (*settingsSchema, error) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if c, ok := sc.m[source]; ok && c.raw == string(raw) {
		return c, nil
	}
	c, err := compileSettings(raw)
	if err != nil {
		return nil, err
	}
	if sc.m == nil {
		sc.m = map[string]*settingsSchema{}
	}
	sc.m[source] = c
	return c, nil
}
