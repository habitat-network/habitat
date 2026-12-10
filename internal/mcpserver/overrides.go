package mcpserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/habitat-network/habitat/internal/fedsearch"
)

// TextOverridesHeader, when the server is built WithTextOverrides, carries
// TextOverrides as base64-encoded JSON, replacing the text agents see for that
// MCP session. integration/mcp-evals uses it to compare wordings without
// rebuilding pear.
const TextOverridesHeader = "X-Habitat-Mcp-Text-Overrides"

// TextOverrides replaces the text MCP clients are sent. A nil field keeps the
// built-in text; an empty one sends none.
type TextOverrides struct {
	// Instructions replaces serverInstructions.
	Instructions *string `json:"instructions,omitempty"`
	// ContextDescription replaces getContextDescription.
	ContextDescription *string `json:"context_description,omitempty"`
}

// EncodeHeader encodes o as a TextOverridesHeader value.
func (o TextOverrides) EncodeHeader() (string, error) {
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// parseTextOverrides decodes a TextOverridesHeader value. An empty value is
// no overrides.
func parseTextOverrides(header string) (TextOverrides, error) {
	var o TextOverrides
	if header == "" {
		return o, nil
	}
	data, err := base64.StdEncoding.DecodeString(header)
	if err != nil {
		return o, fmt.Errorf("decoding %s: %w", TextOverridesHeader, err)
	}
	// Reject unknown fields, so a misspelt override fails loudly instead of
	// quietly measuring the built-in text.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return o, fmt.Errorf("parsing %s: %w", TextOverridesHeader, err)
	}
	return o, nil
}

// textOr returns *override, or builtIn when override is nil.
func textOr(override *string, builtIn string) string {
	if override != nil {
		return *override
	}
	return builtIn
}

// Option configures New.
type Option func(*options)

type options struct {
	textOverrides bool
	search        *fedsearch.Service
	searchTools   SearchTools
	selector      ToolSelector
	audit         AuditLog
	memories      Memories
}

// WithSearch makes get_context search with s, which federates the search
// across Habitat records and the caller's connected apps. tools names the
// search tool behind each connected app's backend of s (in production,
// mcpsearch.DefaultRegistry), so a session searches only through tools its
// grant allows; a backend tools doesn't know is never searched. Without it
// get_context only suggests tools.
func WithSearch(s *fedsearch.Service, tools SearchTools) Option {
	return func(o *options) { o.search, o.searchTools = s, tools }
}

// WithToolSelector sets how get_context ranks connected servers' tools for a
// query. The default is LexicalSelector.
func WithToolSelector(s ToolSelector) Option {
	return func(o *options) { o.selector = s }
}

// WithTextOverrides lets requests override the instructions and the search
// tool's description with TextOverridesHeader. Only for development: it lets
// a caller reword what their own agent is told, nothing more.
func WithTextOverrides() Option {
	return func(o *options) { o.textOverrides = true }
}

// WithMemories offers the "create_memory" tool, which saves memories with m,
// asking the user who can see each one.
func WithMemories(m Memories) Option {
	return func(o *options) { o.memories = m }
}
