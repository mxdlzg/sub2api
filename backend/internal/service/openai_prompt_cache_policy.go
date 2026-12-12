package service

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func supportsOpenAIPromptCacheOptions(account *Account, model string) bool {
	return account != nil && account.IsOpenAI() && (isOpenAIGPT6Model(model) || isOpenAIGPT56Model(model))
}

// applyOpenAIPromptCachePolicy operates on the final Responses wire shape,
// after model mapping, Lite conversion and any instruction normalization.
func applyOpenAIPromptCachePolicy(account *Account, model string, body []byte) []byte {
	if account == nil {
		return body
	}
	policy, _ := account.Extra["openai_prompt_cache_policy"].(string)
	ttl := "12h"
	switch policy {
	case "default_30m", "mixed":
		ttl = "30m"
	case "default_12h", "force_12h":
	default:
		return body
	}
	if !supportsOpenAIPromptCacheOptions(account, model) {
		return body
	}
	opts := gjson.GetBytes(body, "prompt_cache_options")
	if opts.Exists() && !opts.IsObject() {
		return body
	}
	existing := opts.Get("ttl")
	if existing.Exists() && (policy != "force_12h" || existing.String() == ttl) {
		return body
	}
	next := body
	if policy == "mixed" {
		// Never consume a caller's breakpoint slot or mark changing history.
		if mode := opts.Get("mode"); mode.Exists() && mode.String() != "implicit" {
			return body
		}
		if bytes.Contains(body, []byte(`"prompt_cache_breakpoint"`)) ||
			gjson.GetBytes(body, "previous_response_id").String() != "" {
			return body
		}
		var path, plain string
		index := 0
		input := gjson.GetBytes(body, "input")
		if !input.IsArray() {
			return body
		}
		input.ForEach(func(_, item gjson.Result) bool {
			typ := item.Get("type").String()
			if typ == "additional_tools" {
				index++
				return true
			}
			if (typ == "" || typ == "message") && item.Get("role").String() == "developer" {
				content := item.Get("content")
				if content.Type == gjson.String && strings.TrimSpace(content.Str) != "" {
					path = fmt.Sprintf("input.%d.content", index)
					plain = content.Str
				} else if content.IsArray() {
					for i, part := range content.Array() {
						if part.Get("type").String() != "input_text" || strings.TrimSpace(part.Get("text").String()) == "" ||
							part.Get("prompt_cache_breakpoint").Exists() {
							path = ""
							break
						}
						path = fmt.Sprintf("input.%d.content.%d.prompt_cache_breakpoint", index, i)
					}
				}
			}
			return false
		})
		if path == "" {
			return body
		}
		var err error
		if plain != "" {
			next, err = sjson.SetBytes(body, path, []any{map[string]any{
				"type":                    "input_text",
				"text":                    plain,
				"prompt_cache_breakpoint": map[string]string{"mode": "explicit", "ttl": "12h"},
			}})
		} else {
			next, err = sjson.SetRawBytes(body, path, []byte(`{"mode":"explicit","ttl":"12h"}`))
		}
		if err != nil {
			return body
		}
	}
	updated, err := sjson.SetBytes(next, "prompt_cache_options.ttl", ttl)
	if err != nil {
		return body
	}
	return updated
}

// Converted messages and chat requests have their own retry loops. Rebuild
// them from the caller's original request at most once without our override.
type skipCompatCachePolicyKey struct{}

func prepareCompatPromptCache(ctx context.Context, account *Account, model string, body []byte) ([]byte, openAIPromptCacheAttempt) {
	if ctx != nil && ctx.Value(skipCompatCachePolicyKey{}) == true {
		return body, openAIPromptCacheAttempt{}
	}
	next := applyOpenAIPromptCachePolicy(account, model, body)
	if bytes.Equal(next, body) {
		return body, openAIPromptCacheAttempt{}
	}
	return next, openAIPromptCacheAttempt{original: body, edited: next}
}

// Only retry a rejected gateway edit. Keep the caller's original options,
// including an explicit TTL, and never undo unrelated retry repairs.
type openAIPromptCacheAttempt struct {
	original []byte
	edited   []byte
}

func (s *OpenAIGatewayService) prepareHTTPPromptCache(c *gin.Context, account *Account, model string, body []byte, compact bool) ([]byte, openAIPromptCacheAttempt) {
	if compact || account == nil || rawOpenAIResponsesRequestPathSuffix(c) != "" {
		return body, openAIPromptCacheAttempt{}
	}
	next := applyOpenAIPromptCachePolicy(account, model, body)
	if enabled, _ := account.Extra["openai_prompt_cache_diagnostics"].(bool); enabled && supportsOpenAIPromptCacheOptions(account, model) {
		next = s.preparePromptCacheComparison(c, account, next)
	}
	if bytes.Equal(next, body) {
		return body, openAIPromptCacheAttempt{}
	}
	return next, openAIPromptCacheAttempt{original: body, edited: next}
}

func (a *openAIPromptCacheAttempt) rollback(status int, body, response []byte) []byte {
	if len(a.edited) == 0 || status != http.StatusBadRequest || !bytes.Equal(body, a.edited) {
		return nil
	}
	code := strings.ToLower(extractUpstreamErrorCode(response))
	msg := strings.ToLower(extractUpstreamErrorMessage(response))
	param := strings.ToLower(gjson.GetBytes(response, "error.param").String())
	if !isExplicitOpenAIResponsesFieldRejection(code, msg) && !strings.Contains(msg, "not supported") &&
		!strings.Contains(msg, "unrecognized request argument") {
		return nil
	}
	if param == "" {
		param = msg
	}
	if !strings.Contains(param, "prompt_cache_options") && !strings.Contains(param, "prompt_cache_breakpoint") {
		return nil
	}
	// Diagnostics support may lag TTL support. If just the auto-comparison
	// was rejected, keep the requested lifetime for the retry.
	if strings.Contains(param, "comparison_response_id") &&
		!gjson.GetBytes(a.original, "prompt_cache_options.comparison_response_id").Exists() &&
		gjson.GetBytes(body, "prompt_cache_options.comparison_response_id").Exists() {
		if retry, err := sjson.DeleteBytes(body, "prompt_cache_options.comparison_response_id"); err == nil {
			if gjson.GetBytes(retry, "prompt_cache_options").Raw == "{}" && !gjson.GetBytes(a.original, "prompt_cache_options").Exists() {
				retry = a.original
			}
			a.edited = retry
			if bytes.Equal(retry, a.original) {
				*a = openAIPromptCacheAttempt{}
			}
			return retry
		}
	}
	original := a.original
	*a = openAIPromptCacheAttempt{}
	return original
}
