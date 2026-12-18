package service

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCachefixWSSystemRoles(t *testing.T) {
	const model = "gpt-6.3-astra"
	const raw = `{"type":"response.create","instructions":"turn","input":[{"type":"additional_tools","role":"developer","id":"at_a-b"},{"type":"configuration_update"},{"role":"system","content":"base"},{"role":"user","content":"system"},{"role":"system","content":"update"}]}`
	body := []byte(raw)
	out, err := normalizeCodexWSSystemRoles(body, model)
	require.NoError(t, err)
	require.Equal(t, raw, string(body))
	require.Equal(t, strings.ReplaceAll(raw, `"role":"system"`, `"role":"developer"`), string(out))
	legacy, err := normalizeCodexWSSystemRoles(body, "gpt-6.1-sol")
	require.NoError(t, err)
	require.Equal(t, body, legacy)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"openai_prompt_cache_policy": "mixed"}}
	mixed := applyOpenAIPromptCachePolicy(account, model, out)
	require.Equal(t, "12h", gjson.GetBytes(mixed, "input.2.content.0.prompt_cache_breakpoint.ttl").String())
	require.Equal(t, "30m", gjson.GetBytes(mixed, "prompt_cache_options.ttl").String())
	require.Equal(t, "at_a-b", gjson.GetBytes(mixed, "input.0.id").String())
	require.Equal(t, "turn", gjson.GetBytes(mixed, "instructions").String())
}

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
