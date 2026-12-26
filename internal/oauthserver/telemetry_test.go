package oauthserver

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans records the spans of the whole test binary from its first call
// on. The global tracer provider can be delegated to only once.
var recordSpans = sync.OnceValue(func() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	return rec
})

// tracedBy is everything the spans run starts say, as text.
func tracedBy(t *testing.T, run func()) string {
	t.Helper()
	rec := recordSpans()
	before := len(rec.Ended())
	run()
	spans := rec.Ended()[before:]
	require.NotEmpty(t, spans)
	var said strings.Builder
	for _, span := range spans {
		fmt.Fprintln(&said, span.Name(), span.Status(), span.Attributes(), span.Events())
	}
	return said.String()
}

// Whoever knows the signature of a used code or refresh token can end its
// session.
func TestTracesHaveNoSignatures(t *testing.T) {
	o := newTestServer(t)
	advance := moveClock(o)
	params := newRequestForm()
	clientID := params.Get("client_id")
	var secrets []string
	know := func(kind fosite.TokenType, token string) {
		secrets = append(secrets, token, signatureOf(t, o, kind, token))
	}

	traced := tracedBy(t, func() {
		code := signIn(t, o, ATProto, params)
		know(fosite.AuthorizeCode, code)
		secrets = append(secrets, storedCode(t, o, code).RequestID)
		first := requestTokens(t, o, codeForm(clientID, code))
		know(fosite.RefreshToken, first.Refresh)
		// Its family is named after its signature.
		makeOld(t, o, clientID, first.Refresh)
		second := requestTokens(t, o, refreshForm(clientID, first.Refresh))
		know(fosite.RefreshToken, second.Refresh)
		for _, access := range []string{first.Access, second.Access} {
			secrets = append(secrets, access, access[strings.LastIndex(access, ".")+1:])
		}
		advance(pastGrace)
		requireInvalidGrant(t, o, refreshForm(clientID, first.Refresh), refreshWasUsed)
		requireInvalidGrant(t, o, codeForm(clientID, code), codeWasUsed)
	})

	require.Contains(t, traced, "RotateRefreshToken")
	for _, secret := range secrets {
		// NotContains would print every span.
		require.False(t, strings.Contains(traced, secret), secret)
	}
}
