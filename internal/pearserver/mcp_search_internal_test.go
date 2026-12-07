package pearserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/fedsearch"
	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/recordwire"
	"github.com/habitat-network/habitat/internal/search"
)

func TestMcpSearchOutputMapsPage(t *testing.T) {
	data, err := json.Marshal(search.RecordData{
		Space: "at:space/did:plc:org/com.example.type/k", Collection: "com.example.note",
		Value: map[string]any{"text": "hi"},
	})
	require.NoError(t, err)
	out := newMCPSearchOutput(fedsearch.Page{
		Results: []fedsearch.Result{
			{
				Backend: "records",
				Kind:    search.ResultKind,
				ID:      "ats://r",
				URL:     "ats://r",
				Data:    data,
			},
			{Backend: "mcp:slack/slack-messages", Kind: "item", ID: "u", Title: "Issue", URL: "u"},
		},
		Backends: []fedsearch.BackendStatus{
			{
				BackendState: fedsearch.BackendState{
					ID: "records", Kind: "records", Name: "Habitat records",
					Status: fedsearch.StatusOK, Count: 1, Elapsed: 30 * time.Millisecond,
				},
				Cursor: "c1",
			},
			{BackendState: fedsearch.BackendState{
				ID:     "mcp:slack/slack-messages",
				Kind:   "mcp",
				Name:   "slack",
				Status: fedsearch.StatusError,
				Error: &fedsearch.BackendError{
					Code:    fedsearch.CodeUpstreamError,
					Message: "rate limited",
				},
			}},
		},
		Cursor:  "next",
		Ranking: fedsearch.RankingReranker,
	})
	require.Equal(t, recordwire.McpSearchOutput{
		Results: []recordwire.McpSearchResult{
			{
				McpSearch_Result: habitat.McpSearch_Result{
					Backend: "records", Kind: "record", Id: "ats://r", Url: opt.String("ats://r"),
				},
				Record: &recordwire.McpSearchRecord{
					McpSearch_Record: habitat.McpSearch_Record{
						Space:      "at:space/did:plc:org/com.example.type/k",
						Collection: opt.String("com.example.note"),
					},
					Value: map[string]any{"text": "hi"},
				},
			},
			{McpSearch_Result: habitat.McpSearch_Result{
				Backend: "mcp:slack/slack-messages", Kind: "item", Id: "u",
				Title: opt.String("Issue"), Url: opt.String("u"),
			}},
		},
		McpSearch_Output: habitat.McpSearch_Output{Backends: []*habitat.McpSearch_Backend{
			{
				Id: "records", Kind: "records", Name: "Habitat records", Status: "ok",
				Count: 1, ElapsedMs: opt.NonZero[int64](30), Cursor: opt.String("c1"),
			},
			{
				Id: "mcp:slack/slack-messages", Kind: "mcp", Name: "slack", Status: "error",
				ErrorCode: opt.String("upstream_error"), Error: opt.String("rate limited"),
			},
		},
			Cursor:  opt.String("next"),
			Ranking: "reranker",
		},
	}, out)
}
