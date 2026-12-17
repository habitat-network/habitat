package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/fake"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	authntest "github.com/habitat-network/habitat/internal/authn/testutil"
	httpx_testutil "github.com/habitat-network/habitat/internal/httpx/testutil"
	"github.com/habitat-network/habitat/internal/llmgateway"
	llmhandler "github.com/habitat-network/habitat/internal/pear/handlers/llm"
	handlers_testutil "github.com/habitat-network/habitat/internal/pear/handlers/testutil"
)

type fakeLLM struct{ *fake.LLM }

func (fakeLLM) Close() error { return nil }

// failingLLM is a model whose upstream calls always fail.
type failingLLM struct{ fakeLLM }

func (failingLLM) GenerateContent(
	context.Context,
	[]llms.MessageContent,
	...llms.CallOption,
) (*llms.ContentResponse, error) {
	return nil, errors.New("upstream boom")
}

// toolCallingLLM calls the first tool it's offered, recording the names of
// the tools it was offered.
type toolCallingLLM struct {
	fakeLLM
	offered *[]string
}

func (m toolCallingLLM) GenerateContent(
	_ context.Context,
	_ []llms.MessageContent,
	options ...llms.CallOption,
) (*llms.ContentResponse, error) {
	var opts llms.CallOptions
	for _, opt := range options {
		opt(&opts)
	}
	for _, tool := range opts.Tools {
		*m.offered = append(*m.offered, tool.Function.Name)
	}
	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{
		StopReason: "tool_use",
		ToolCalls: []llms.ToolCall{{
			ID: "call_1", Type: "function",
			FunctionCall: &llms.FunctionCall{Name: opts.Tools[0].Function.Name, Arguments: "{}"},
		}},
	}}}, nil
}

// nonStreamingLLM answers without calling the streaming function, as some
// providers do.
type nonStreamingLLM struct{ fakeLLM }

func (nonStreamingLLM) GenerateContent(
	context.Context,
	[]llms.MessageContent,
	...llms.CallOption,
) (*llms.ContentResponse, error) {
	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: "all at once"}}}, nil
}

// sseChunks parses a streamed chat completion's chunks, checking each choice
// index appears at most once per chunk, as OpenAI clients expect.
func sseChunks(t *testing.T, body string) []llmgateway.ChatCompletionChunk {
	t.Helper()
	var chunks []llmgateway.ChatCompletionChunk
	for event := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		data, ok := strings.CutPrefix(event, "data: ")
		require.True(t, ok, event)
		if data == "[DONE]" {
			continue
		}
		var chunk llmgateway.ChatCompletionChunk
		require.NoError(t, json.Unmarshal([]byte(data), &chunk))
		seen := map[int]bool{}
		for _, choice := range chunk.Choices {
			require.False(t, seen[choice.Index], "choice %d twice in %s", choice.Index, data)
			seen[choice.Index] = true
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

func fakeModels(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
	return fakeLLM{fake.NewFakeLLM([]string{"hello there"})}, nil
}

func TestServerLlmConnectionsRequireConfigureAction(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, alice)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	var none struct{}
	require.Equal(t, http.StatusUnauthorized, client.Procedure(
		ts.Handler(llmhandler.AddConnection),
		habitat.NetworkHabitatLlmAddConnectionInput{
			Org: orgDID, Name: "gpt", Provider: "openai", Model: "gpt-4o", ApiKey: "k",
		},
		&none,
	))
}

func TestServerLlmConnectionsAdminFlow(t *testing.T) {
	client := httpx_testutil.NewTestXRPCClient(t)
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)

	var added habitat.NetworkHabitatLlmAddConnectionOutput
	require.Equal(t, http.StatusOK, client.Procedure(
		ts.Handler(llmhandler.AddConnection),
		habitat.NetworkHabitatLlmAddConnectionInput{
			Org: orgDID, Name: "gpt", Provider: "openai", Model: "gpt-4o", ApiKey: "sk-secret",
		},
		&added,
	))
	require.True(t, added.Connection.HasApiKey)

	// A bad provider is the caller's mistake.
	var none struct{}
	require.Equal(t, http.StatusBadRequest, client.Procedure(
		ts.Handler(llmhandler.AddConnection),
		habitat.NetworkHabitatLlmAddConnectionInput{
			Org: orgDID, Name: "x", Provider: "nope", Model: "m", ApiKey: "k",
		},
		&none,
	))

	var updated habitat.NetworkHabitatLlmUpdateConnectionOutput
	require.Equal(t, http.StatusOK, client.Procedure(
		ts.Handler(llmhandler.UpdateConnection),
		habitat.NetworkHabitatLlmUpdateConnectionInput{Org: orgDID, Id: "gpt", Model: "gpt-4.1"},
		&updated,
	))
	require.Equal(t, "gpt-4.1", updated.Connection.Model)

	var listed habitat.NetworkHabitatLlmListConnectionsOutput
	require.Equal(t, http.StatusOK, client.Query(
		ts.Handler(llmhandler.ListConnections), url.Values{"org": {orgDID}}, &listed,
	))
	require.Len(t, listed.Connections, 1)
	// The key is never returned.
	raw, err := json.Marshal(listed)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "sk-secret")

	require.Equal(t, http.StatusOK, client.Procedure(
		ts.Handler(llmhandler.RemoveConnection),
		habitat.NetworkHabitatLlmRemoveConnectionInput{Org: orgDID, Id: "gpt"},
		&none,
	))
	require.Equal(t, http.StatusBadRequest, client.Procedure(
		ts.Handler(llmhandler.RemoveConnection),
		habitat.NetworkHabitatLlmRemoveConnectionInput{Org: orgDID, Id: "gpt"},
		&none,
	))
}

func TestServerLlmOpenAICompatibleAPI(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	// Rebuild with fake models over the same stores.
	ts = handlers_testutil.NewTestServer(t,
		handlers_testutil.WithDB(ts.DB),
		handlers_testutil.WithFGA(ts.FGA),
		handlers_testutil.WithSpaceStore(ts.SpaceStore),
		handlers_testutil.WithVerifier(
			authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: admin}},
		),
		handlers_testutil.WithLLMModelFactory(fakeModels),
	)
	_, err := ts.LLMStore.Add(t.Context(), syntax.DID(orgDID), llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "k",
		Actor: admin,
	})
	require.NoError(t, err)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/llm/"+orgDID+"/v1"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		ts.Server.ServeHTTP(w, req)
		return w
	}

	t.Run("lists models", func(t *testing.T) {
		w := do(http.MethodGet, "/models", "")
		require.Equal(t, http.StatusOK, w.Code)
		var list llmgateway.ModelList
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		require.Equal(t, "list", list.Object)
		require.Equal(t, "gpt", list.Data[0].ID)
	})

	t.Run("completes a chat", func(t *testing.T) {
		w := do(http.MethodPost, "/chat/completions",
			`{"model":"gpt","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, w.Code)
		var got llmgateway.ChatCompletion
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Equal(t, "hello there", *got.Choices[0].Message.Content)
		require.Equal(t, "stop", got.Choices[0].FinishReason)
		require.Equal(t, "gpt", got.Model)
	})

	t.Run("streams a chat", func(t *testing.T) {
		w := do(http.MethodPost, "/chat/completions",
			`{"model":"gpt","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
		body := w.Body.String()
		require.Contains(t, body, `"content":"hello there"`)
		require.Contains(t, body, `"finish_reason":"stop"`)
		require.True(t, strings.HasSuffix(body, "data: [DONE]\n\n"))
	})

	t.Run("unknown model is an OpenAI-format 404", func(t *testing.T) {
		w := do(http.MethodPost, "/chat/completions",
			`{"model":"nope","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusNotFound, w.Code)
		require.Contains(t, w.Body.String(), `"code":"model_not_found"`)
	})

	t.Run("rejects an invalid request", func(t *testing.T) {
		w := do(http.MethodPost, "/chat/completions", `{"model":"gpt","messages":[]}`)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "invalid_request_error")
	})

	t.Run("replays a streamed request with tools as events", func(t *testing.T) {
		w := do(http.MethodPost, "/chat/completions",
			`{"model":"gpt","stream":true,"stream_options":{"include_usage":true},`+
				`"messages":[{"role":"user","content":"hi"}],`+
				`"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
		body := w.Body.String()
		require.Contains(t, body, `"content":"hello there"`)
		require.True(t, strings.HasSuffix(body, "data: [DONE]\n\n"))
	})

	t.Run("passes MCP tool names through providers that reject them", func(t *testing.T) {
		var offered []string
		calling := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: admin}},
			),
			handlers_testutil.WithLLMModelFactory(
				func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
					return toolCallingLLM{fakeLLM{fake.NewFakeLLM(nil)}, &offered}, nil
				}),
		)
		req := httptest.NewRequest(http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt","messages":[{"role":"user","content":"hi"}],`+
				`"tools":[{"type":"function","function":{"name":"github:get_me"}}]}`))
		w := httptest.NewRecorder()
		calling.Server.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		require.Len(t, offered, 1)
		require.Regexp(t, `^[A-Za-z0-9_-]{1,64}$`, offered[0])
		var got llmgateway.ChatCompletion
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Equal(t, "tool_calls", got.Choices[0].FinishReason)
		require.Equal(t, "github:get_me", got.Choices[0].Message.ToolCalls[0].Function.Name)
	})

	t.Run("replays a streamed tool call with its finish reason", func(t *testing.T) {
		var offered []string
		calling := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: admin}},
			),
			handlers_testutil.WithLLMModelFactory(
				func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
					return toolCallingLLM{fakeLLM{fake.NewFakeLLM(nil)}, &offered}, nil
				}),
		)
		req := httptest.NewRequest(http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt","stream":true,`+
				`"messages":[{"role":"user","content":"hi"}],`+
				`"tools":[{"type":"function","function":{"name":"github:get_me"}}]}`))
		w := httptest.NewRecorder()
		calling.Server.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())

		var reasons []string
		var calls []llmgateway.ChunkToolCall
		for _, chunk := range sseChunks(t, w.Body.String()) {
			first := chunk.Choices[0]
			calls = append(calls, first.Delta.ToolCalls...)
			if first.FinishReason != nil {
				reasons = append(reasons, *first.FinishReason)
			}
		}
		require.Equal(t, []string{"tool_calls"}, reasons)
		require.Len(t, calls, 1)
		require.Equal(t, "github:get_me", calls[0].Function.Name)
	})

	t.Run("streams a reply the provider didn't stream", func(t *testing.T) {
		quiet := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: admin}},
			),
			handlers_testutil.WithLLMModelFactory(
				func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
					return nonStreamingLLM{fakeLLM{fake.NewFakeLLM(nil)}}, nil
				}),
		)
		req := httptest.NewRequest(http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions",
			strings.NewReader(`{"model":"gpt","stream":true,`+
				`"messages":[{"role":"user","content":"hi"}]}`))
		w := httptest.NewRecorder()
		quiet.Server.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var content strings.Builder
		for _, chunk := range sseChunks(t, w.Body.String()) {
			for _, choice := range chunk.Choices {
				content.WriteString(choice.Delta.Content)
			}
		}
		require.Equal(t, "all at once", content.String())
	})

	t.Run("upstream failures are bad gateway errors", func(t *testing.T) {
		failing := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Caller: authn.Account{DID: admin}},
			),
			handlers_testutil.WithLLMModelFactory(
				func(context.Context, llmgateway.ModelConfig) (llmgateway.Model, error) {
					return failingLLM{fakeLLM{fake.NewFakeLLM(nil)}}, nil
				}),
		)
		for _, body := range []string{
			`{"model":"gpt","messages":[{"role":"user","content":"hi"}]}`,
			`{"model":"gpt","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		} {
			req := httptest.NewRequest(http.MethodPost, "/llm/"+orgDID+"/v1/chat/completions",
				strings.NewReader(body))
			w := httptest.NewRecorder()
			failing.Server.ServeHTTP(w, req)
			require.Equal(t, http.StatusBadGateway, w.Code)
			require.Contains(t, w.Body.String(), "upstream boom")
		}
	})
}

// The OpenAI-compatible API serves an org's models only to its members, and
// reports refusals in OpenAI's error format.
func TestServerLlmOpenAICompatibleAPIAuth(t *testing.T) {
	ts := handlers_testutil.NewServiceAuthServer(t, admin)
	orgDID := handlers_testutil.NewTestGroup(t, ts, "acme", admin)
	_, err := ts.LLMStore.Add(t.Context(), syntax.DID(orgDID), llmgateway.NewConnection{
		Name: "gpt", Provider: llmgateway.ProviderOpenAI, Model: "gpt-4o", APIKey: "k",
		Actor: admin,
	})
	require.NoError(t, err)

	get := func(ts *handlers_testutil.TestServer, org string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/llm/"+org+"/v1/models", http.NoBody)
		w := httptest.NewRecorder()
		ts.Server.ServeHTTP(w, req)
		return w
	}

	t.Run("a non-member is refused", func(t *testing.T) {
		w := get(handlers_testutil.NewTestServerAs(t, ts, bob, authn.ValidatorMethodOAuth), orgDID)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), `"code":"not_a_member"`)
	})

	t.Run("another org's models aren't listed", func(t *testing.T) {
		otherDID := handlers_testutil.NewTestGroup(t, ts, "other", bob)
		w := get(
			handlers_testutil.NewTestServerAs(t, ts, bob, authn.ValidatorMethodOAuth),
			otherDID,
		)
		require.Equal(t, http.StatusOK, w.Code)
		var list llmgateway.ModelList
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		require.Empty(t, list.Data)
	})

	t.Run("the org must be a DID", func(t *testing.T) {
		w := get(ts, "acme.example.com")
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), `"code":"invalid_org"`)
	})

	t.Run("an unauthenticated caller is refused", func(t *testing.T) {
		unauthed := handlers_testutil.NewTestServer(t,
			handlers_testutil.WithDB(ts.DB),
			handlers_testutil.WithFGA(ts.FGA),
			handlers_testutil.WithSpaceStore(ts.SpaceStore),
			handlers_testutil.WithVerifier(
				authn.ValidatorMethodOAuth, &authntest.Verifier{Err: authn.ErrInvalidCredential},
			),
		)
		w := get(unauthed, orgDID)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	})
}
