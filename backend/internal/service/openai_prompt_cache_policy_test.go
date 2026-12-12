package service

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPromptCachePolicy(t *testing.T) {
	const model = "gpt-6.3-astra"
	const raw = `{"model":"gpt-6.3-astra","prompt_cache_key":"thread","prompt_cache_options":{"mode":"implicit","comparison_response_id":"resp_old"},"input":[{"type":"additional_tools","role":"developer","tools":[]},{"role":"developer","content":[{"type":"input_text","text":"base"}]},{"role":"user","content":"hello"}]}`
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{}}
	for policy, want := range map[string]string{"inherit": "", "unknown": "", "default_30m": "30m", "default_12h": "12h", "force_12h": "12h", "mixed": "30m"} {
		t.Run(policy, func(t *testing.T) {
			account.Extra["openai_prompt_cache_policy"] = policy
			out := applyOpenAIPromptCachePolicy(account, model, []byte(raw))
			require.Equal(t, want, gjson.GetBytes(out, "prompt_cache_options.ttl").String())
			require.Equal(t, "resp_old", gjson.GetBytes(out, "prompt_cache_options.comparison_response_id").String())
			require.Equal(t, "thread", gjson.GetBytes(out, "prompt_cache_key").String())
			require.Equal(t, policy == "mixed", gjson.GetBytes(out, "input.1.content.0.prompt_cache_breakpoint").Exists())
			require.False(t, gjson.GetBytes(out, "input.0.prompt_cache_breakpoint").Exists())
			if policy == "mixed" {
				require.JSONEq(t, `{"mode":"explicit","ttl":"12h"}`, gjson.GetBytes(out, "input.1.content.0.prompt_cache_breakpoint").Raw)
			}
			require.Equal(t, out, applyOpenAIPromptCachePolicy(account, model, out))
		})
	}
	account.Extra["openai_prompt_cache_policy"] = "mixed"
	for _, body := range []string{
		`{"input":[{"role":"user","content":"hello"}]}`,
		`{"input":[{"role":"developer","content":[{"type":"input_text","text":"base","prompt_cache_breakpoint":{"ttl":"30m"}}]}]}`,
		`{"prompt_cache_options":{"mode":"explicit"},"input":[{"role":"developer","content":[{"type":"input_text","text":"base"}]}]}`,
		`{"previous_response_id":"resp_2","input":[{"role":"developer","content":[{"type":"input_text","text":"update"}]}]}`,
	} {
		require.Equal(t, body, string(applyOpenAIPromptCachePolicy(account, model, []byte(body))))
	}
	explicit := []byte(`{"prompt_cache_options":{"ttl":"30m"}}`)
	account.Extra["openai_prompt_cache_policy"] = "default_12h"
	require.Equal(t, explicit, applyOpenAIPromptCachePolicy(account, model, explicit))
	account.Extra["openai_prompt_cache_policy"] = "force_12h"
	require.JSONEq(t, `{"prompt_cache_options":{"ttl":"12h"}}`, string(applyOpenAIPromptCachePolicy(account, model, explicit)))
	require.Equal(t, explicit, applyOpenAIPromptCachePolicy(account, "gpt-5.4", explicit))
	require.Equal(t, explicit, applyOpenAIPromptCachePolicy(&Account{Platform: PlatformGrok, Extra: account.Extra}, model, explicit))
}

func TestPromptCacheHTTPFallback(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"openai_prompt_cache_policy": "default_12h"}}
	s := &OpenAIGatewayService{}
	body := []byte(`{"prompt_cache_options":{"mode":"implicit"},"input":"hi"}`)
	edited, attempt := s.prepareHTTPPromptCache(c, account, "gpt-6.2-sol", body, false)
	rejection := []byte(`{"error":{"message":"Unsupported parameter: prompt_cache_options"}}`)
	require.NotEqual(t, body, edited)
	require.Nil(t, attempt.rollback(500, edited, rejection))
	require.Nil(t, attempt.rollback(400, edited, []byte(`{"error":{"message":"Unsupported parameter: tools"}}`)))
	require.Equal(t, body, attempt.rollback(400, edited, rejection))
	require.Nil(t, attempt.rollback(400, edited, rejection))
	for _, path := range []string{"/responses/compact", "/v1/responses/input_tokens"} {
		c.Request = httptest.NewRequest("POST", path, nil)
		original, _ := s.prepareHTTPPromptCache(c, account, "gpt-6.2-sol", body, false)
		require.Equal(t, body, original)
	}
}

func TestGPT63ResponsesLiteDeveloperPrefix(t *testing.T) {
	const model = "gpt-6.3-astra"
	require.True(t, openai.UsesTurnScopedInstructions(model+"-2026-12-11"))
	require.False(t, openai.UsesTurnScopedInstructions("gpt-6.1-sol"))
	base := defaultCodexSynthInstructions(model)
	tools := map[string]any{"role": "developer", "type": "additional_tools", "id": "at_1"}
	input := []any{tools, codexDeveloperMessage(base)}
	req := map[string]any{"input": input, "instructions": base + "\n\nOnly now"}
	require.True(t, normalizeCodexCacheableInstructions(req, model, true, false))
	require.Equal(t, "Only now", req["instructions"])
	require.Equal(t, input, req["input"])
	_, err := applyForcedCodexInstructionsTemplate(req, "Extra\n{{ .ExistingInstructions }}", forcedCodexInstructionsTemplateData{UpstreamModel: model})
	require.NoError(t, err)
	require.Equal(t, []any{tools, codexDeveloperMessage("Extra\n" + base)}, req["input"])
}
