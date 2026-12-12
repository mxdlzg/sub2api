//go:build unit

package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func promptCacheContext(group, user, key int64, session string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session-id", session)
	c.Set("api_key", &APIKey{ID: key, GroupID: &group})
	SetOpenAIHTTPResponseOwner(c, user, key)
	return c
}

func TestLegacyDiagnosticFlagDoesNotInjectComparison(t *testing.T) {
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
			require.Equal(t, 250, usage.CacheReadInputTokens)
			next := promptCacheContext(1, 2, 3, "private-session")
			original := []byte(request)
			body, _ = s.prepareHTTPPromptCache(next, account, model, original, false)
			require.Equal(t, request, string(original))
			require.Equal(t, "12h", gjson.GetBytes(body, "prompt_cache_options.ttl").String())
			require.False(t, gjson.GetBytes(body, "prompt_cache_options.comparison_response_id").Exists())
		})
	}
}
