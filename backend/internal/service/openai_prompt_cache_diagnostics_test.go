//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func promptCacheContext(group, user, key int64, session string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session-id", session)
	c.Set("api_key", &APIKey{ID: key, GroupID: &group})
	SetOpenAIHTTPResponseOwner(c, user, key)
	return c
}

func TestPromptCacheComparisonResponsePaths(t *testing.T) {
	const model = "gpt-6.3-astra"
	const request = `{"model":"gpt-6.3-astra","prompt_cache_options":{"ttl":"12h"}}`
	const response = `{"id":"resp_first","status":"completed","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":300,"input_tokens_details":{"cached_tokens":250,"cache_write_tokens":50,"cache_write_tokens_details":{"ttl_12h_tokens":50,"ttl_30m_tokens":0}},"output_tokens":1}}`
	for _, path := range []string{"json", "sse", "passthrough_json", "passthrough_sse"} {
		t.Run(path, func(t *testing.T) {
			s := &OpenAIGatewayService{}
			t.Cleanup(s.CloseOpenAIWSPool)
			account := &Account{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"openai_prompt_cache_diagnostics": true}}
			c := promptCacheContext(1, 2, 3, "private-session")
			body, _ := s.prepareHTTPPromptCache(c, account, model, []byte(request), false)
			require.Equal(t, request, string(body))
			payload, contentType := response, "application/json"
			if strings.HasSuffix(path, "sse") {
				payload = `data: {"type":"response.completed","response":` + response + "}\n\n"
				contentType = "text/event-stream"
			}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(payload))}
			ctx := c.Request.Context()
			var usage *OpenAIUsage
			switch path {
			case "json":
				result, err := s.handleNonStreamingResponse(ctx, resp, c, account, model, model)
				require.NoError(t, err)
				usage = result.usage
			case "sse":
				result, err := s.handleStreamingResponse(ctx, resp, c, account, time.Now(), model, model)
				require.NoError(t, err)
				usage = result.usage
			case "passthrough_json":
				result, err := s.handleNonStreamingResponsePassthrough(ctx, resp, c, account, model, model)
				require.NoError(t, err)
				usage = result.usage
			case "passthrough_sse":
				result, err := s.handleStreamingResponsePassthrough(ctx, resp, c, account, time.Now(), model, model)
				require.NoError(t, err)
				usage = result.usage
			}
			require.NotNil(t, usage)
			s.recordPromptCacheComparison(c, account, usage)
			next := promptCacheContext(1, 2, 3, "private-session")
			original := []byte(request)
			body, _ = s.prepareHTTPPromptCache(next, account, model, original, false)
			require.Equal(t, request, string(original))
			require.Equal(t, "12h", gjson.GetBytes(body, "prompt_cache_options.ttl").String())
			require.Equal(t, "resp_first", gjson.GetBytes(body, "prompt_cache_options.comparison_response_id").String())

			core, logs := observer.New(zap.InfoLevel)
			next.Request = next.Request.WithContext(logger.IntoContext(next.Request.Context(), zap.New(core)))
			observed := upstreamResponseModelObserverFromContext(next)
			observed.ObserveOpenAI([]byte(`{"response":{"id":"resp_next","prompt_cache_diagnostics":{"type":"cache_miss","reason":"tools_changed","cache_missed_tokens":200}}}`), "response.completed")
			s.recordPromptCacheComparison(next, account, usage)
			events := logs.FilterMessage("openai.prompt_cache_diagnostics").All()
			require.Len(t, events, 1)
			fields := events[0].ContextMap()
			require.Equal(t, "tools_changed", fields["reason"])
			require.EqualValues(t, 200, fields["cache_missed_tokens"])
			require.EqualValues(t, 50, fields["ttl_12h_tokens"])
			require.NotContains(t, fields["session_hash"], "private-session")
		})
	}
}

func TestPromptCacheComparisonIsolation(t *testing.T) {
	s := &OpenAIGatewayService{}
	t.Cleanup(s.CloseOpenAIWSPool)
	account := &Account{ID: 4, Platform: PlatformOpenAI, Extra: map[string]any{"openai_prompt_cache_diagnostics": true}}
	body := []byte(`{"model":"gpt-6.2-astra","prompt_cache_key":"shared"}`)
	c := promptCacheContext(1, 2, 3, "shared")
	s.preparePromptCacheComparison(c, account, body)
	watch := upstreamResponseModelObserverFromContext(c)
	require.NotNil(t, watch)
	watch.ObserveOpenAI([]byte(`{"id":"resp_failed","status":"failed"}`), "response.failed")
	require.Empty(t, watch.promptCache.responseID)
	watch.ObserveOpenAI([]byte(`{"id":"resp_incomplete","status":"incomplete"}`), "response.done")
	require.Empty(t, watch.promptCache.responseID)
	watch.ObserveOpenAI([]byte(`{"id":"resp_good","status":"completed","prompt_cache_diagnostics":{"type":"cache_miss","reason":"private text"}}`), "")
	require.Equal(t, "unknown", watch.promptCache.reason)
	s.recordPromptCacheComparison(c, account, nil)
	require.Equal(t, 1, s.promptCacheComparisons.ItemCount())
	for _, other := range []*gin.Context{
		promptCacheContext(5, 2, 3, "shared"), promptCacheContext(1, 5, 3, "shared"),
		promptCacheContext(1, 2, 5, "shared"), promptCacheContext(1, 2, 3, "different"),
		promptCacheContext(1, 2, 3, ""), promptCacheContext(1, 0, 0, "shared"),
	} {
		require.Equal(t, body, s.preparePromptCacheComparison(other, account, body))
	}
	account.ID = 5
	require.Equal(t, body, s.preparePromptCacheComparison(c, account, body))
	account.ID = 4
	explicit := []byte(`{"model":"gpt-6.2-astra","prompt_cache_options":{"comparison_response_id":"resp_client"}}`)
	require.Equal(t, explicit, s.preparePromptCacheComparison(c, account, explicit))
	require.Equal(t, "resp_good", gjson.GetBytes(s.preparePromptCacheComparison(c, account, body), "prompt_cache_options.comparison_response_id").String())
	account.Extra["openai_prompt_cache_diagnostics"] = false
	require.Equal(t, body, s.preparePromptCacheComparison(c, account, body))
}
