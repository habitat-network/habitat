// Package mcpaudit keeps the audit log of tool calls made through pear's MCP
// server (internal/mcpserver): which org's endpoint was called, which OAuth
// client made the call, the account it acted as and who authorized it, which
// tool ran (and on which connected server), and how the call went.
package mcpaudit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/authn"
)

// MaxArgumentsBytes is the most of a call's JSON arguments the log keeps.
// Longer arguments are cut and the entry marked ArgumentsTruncated.
const MaxArgumentsBytes = 8 << 10

// MaxErrorBytes is the most of a call's error message the log keeps.
const MaxErrorBytes = 1 << 10

// Outcome is how a tool call ended.
type Outcome string

const (
	// OutcomeOK is a call whose tool returned a result.
	OutcomeOK Outcome = "ok"
	// OutcomeToolError is a call whose tool returned a result flagged isError.
	OutcomeToolError Outcome = "toolError"
	// OutcomeError is a call that failed with a protocol error, such as an
	// unknown tool, a refused permission, or an unreachable server.
	OutcomeError Outcome = "error"
)

// ToolCall is one entry of the audit log.
type ToolCall struct {
	ID int64 `gorm:"column:id;primaryKey;autoIncrement;index:idx_mcp_tool_calls_org_id,priority:2;index:idx_mcp_tool_calls_org_actor_id,priority:3"`
	// Org is the org whose MCP endpoint was called.
	Org syntax.DID `gorm:"column:org;not null;size:255;index:idx_mcp_tool_calls_org_id,priority:1;index:idx_mcp_tool_calls_org_actor_id,priority:1"`
	// CalledAt is when the call arrived.
	CalledAt time.Time `gorm:"column:called_at;not null"`
	// Actor is the account the token acts as: the member for a personal
	// session, the group for a group session.
	Actor syntax.DID `gorm:"column:actor;not null;size:255;index:idx_mcp_tool_calls_org_actor_id,priority:2"`
	// Authorizer is the member who authorized a group session; empty when
	// Actor authorized the session themselves.
	Authorizer string `gorm:"column:authorizer;not null;default:'';size:255"`
	// ClientID is the OAuth client the token was issued to; empty for tokens
	// issued before the log recorded it.
	ClientID authn.ClientID `gorm:"column:client_id;not null;default:''"`
	// ClientName and ClientVersion are what the MCP client called itself on
	// initialize (clientInfo).
	ClientName    string `gorm:"column:client_name;not null;default:''"`
	ClientVersion string `gorm:"column:client_version;not null;default:''"`
	// SessionID is the MCP session the call was made in.
	SessionID string `gorm:"column:session_id;not null;default:''"`
	// Tool is the tool name the client called, such as get_context or
	// github:search_issues.
	Tool string `gorm:"column:tool;not null"`
	// Server and ServerTool are the connected MCP server and its tool that the
	// call ran, for a namespaced tool or call_tool; empty for pear's own tools.
	Server     string `gorm:"column:server;not null;default:'';size:64"`
	ServerTool string `gorm:"column:server_tool;not null;default:''"`
	// Arguments is the call's JSON arguments, cut to MaxArgumentsBytes.
	Arguments          string  `gorm:"column:arguments;not null;default:''"`
	ArgumentsTruncated bool    `gorm:"column:arguments_truncated;not null;default:false"`
	Outcome            Outcome `gorm:"column:outcome;not null;size:16"`
	// Error is the protocol error, or the text of a result flagged isError.
	Error string `gorm:"column:error;not null;default:''"`
	// DurationMs is how long the call took, in milliseconds.
	DurationMs int64 `gorm:"column:duration_ms;not null"`
	// ResultBytes is the size of the result as JSON.
	ResultBytes int64 `gorm:"column:result_bytes;not null;default:0"`
}

func (ToolCall) TableName() string { return "mcp_tool_calls" }

// Models returns the GORM models the audit log persists.
func Models() []any { return []any{&ToolCall{}} }

// Store persists the audit log.
type Store struct {
	db *gorm.DB
}

// NewStore returns a Store on db.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// Record appends call to the log. Its ID is assigned by the database, and
// Arguments and Error are cut to their limits.
func (s *Store) Record(ctx context.Context, call ToolCall) error {
	call.ID = 0
	if len(call.Arguments) > MaxArgumentsBytes {
		call.Arguments = call.Arguments[:MaxArgumentsBytes]
		call.ArgumentsTruncated = true
	}
	if len(call.Error) > MaxErrorBytes {
		call.Error = call.Error[:MaxErrorBytes]
	}
	if err := s.db.WithContext(ctx).Create(&call).Error; err != nil {
		return fmt.Errorf("record mcp tool call: %w", err)
	}
	return nil
}

// ListParams select a page of an org's log.
type ListParams struct {
	Org syntax.DID
	// Actor, when set, keeps only the calls made as that account or that it
	// authorized.
	Actor syntax.DID
	// Cursor is a previous page's NextCursor.
	Cursor string
	// Limit is the page size; DefaultLimit when zero, at most MaxLimit.
	Limit int
}

const (
	DefaultLimit = 50
	MaxLimit     = 100
)

// ErrInvalidCursor is a cursor no page returned.
var ErrInvalidCursor = errors.New("invalid cursor")

// Page is a page of the log, newest first.
type Page struct {
	Calls []ToolCall
	// NextCursor fetches the next (older) page; empty on the last page.
	NextCursor string
}

// List returns a page of p.Org's log, newest first.
func (s *Store) List(ctx context.Context, p ListParams) (Page, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)

	q := s.db.WithContext(ctx).Where("org = ?", p.Org)
	if p.Actor != "" {
		q = q.Where("(actor = ? OR authorizer = ?)", p.Actor, p.Actor)
	}
	if p.Cursor != "" {
		before, err := strconv.ParseInt(p.Cursor, 10, 64)
		if err != nil || before <= 0 {
			return Page{}, ErrInvalidCursor
		}
		q = q.Where("id < ?", before)
	}
	var calls []ToolCall
	if err := q.Order("id DESC").Limit(limit + 1).Find(&calls).Error; err != nil {
		return Page{}, fmt.Errorf("list mcp tool calls: %w", err)
	}
	var page Page
	if len(calls) > limit {
		calls = calls[:limit]
		page.NextCursor = strconv.FormatInt(calls[len(calls)-1].ID, 10)
	}
	page.Calls = calls
	return page, nil
}
