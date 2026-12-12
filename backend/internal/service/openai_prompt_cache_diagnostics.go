package service

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// One observer per upstream attempt. Never carry the comparison response ID
// over to a different user, key, group, account, or conversation on failover.
type openAIPromptCacheComparison struct {
	scope      string
	accountID  int64
	responseID string
	outcome    string
	reason     string
	missed     int64
	reusable   int64
}

func (s *OpenAIGatewayService) preparePromptCacheComparison(c *gin.Context, account *Account, body []byte) []byte {
	if s == nil || c == nil || c.Request == nil || account == nil || account.ID <= 0 ||
		account.Extra["openai_prompt_cache_diagnostics"] != true || openAIResponsesRequestPathSuffix(c) != "" {
		return body
	}
	rawOwner, _ := c.Get(openAIHTTPResponseOwnerContextKey)
	owner, ok := rawOwner.(openAIHTTPResponseOwner)
	if !ok || owner.userID <= 0 || owner.apiKeyID <= 0 {
		return body
	}
	request := parseRawJSONView(body)
	if !supportsOpenAIPromptCacheOptions(account, request.Get("model").String()) {
		return body
	}
	// Never infer a session from shared system prompts, tools or user content.
	source, session := "header", explicitOpenAIHeaderSessionID(c)
	if session == "" {
		key := request.Get("prompt_cache_key")
		if key.Type != gjson.String || strings.TrimSpace(key.Str) == "" {
			return body
		}
		source, session = "key", key.Str
	}
	scope := fmt.Sprintf("%d/%d/%d/%d/%s/%x", getOpenAIGroupIDFromContext(c), owner.userID,
		owner.apiKeyID, account.ID, source, sha256.Sum256([]byte(session)))
	observer := upstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = beginUpstreamResponseModelObservation(c)
	}
	comparison := &openAIPromptCacheComparison{scope: scope, accountID: account.ID, outcome: "baseline"}
	observer.promptCache = comparison
	options := request.Get("prompt_cache_options")
	if options.Exists() && !options.IsObject() {
		return body
	}
	if options.Get("comparison_response_id").Exists() {
		comparison.outcome = "not_reported"
		return body
	}
	raw, ok := s.promptCacheComparisons.Load(scope)
	if !ok {
		return body
	}
	binding, ok := raw.(openAICompatSessionResponseBinding)
	if !ok || binding.ResponseID == "" {
		return body
	}
	// Use the copying variant so an unsupported-option retry retains its
	// original body (including client-specified cache options).
	next, err := sjson.SetBytes(body, "prompt_cache_options.comparison_response_id", binding.ResponseID)
	if err != nil {
		return body
	}
	comparison.outcome = "not_reported"
	return next
}

func (p *openAIPromptCacheComparison) observe(payload []byte, eventType string) {
	switch eventType {
	case "response.completed", "response.done", "", "response":
	default:
		return
	}
	if !gjson.ValidBytes(payload) {
		return
	}
	response := parseRawJSONView(payload)
	if nested := response.Get("response"); nested.IsObject() {
		response = nested
	}
	status := response.Get("status").String()
	if status != "completed" && !(status == "" && eventType == "response.completed") {
		return
	}
	id := response.Get("id").String()
	if !openAIResponseIDPattern.MatchString(id) || openAIResponsesCompletedHasError(payload) {
		return
	}
	p.responseID = strings.Clone(id)
	// Upstream data may be supplied by an arbitrary compatible server. Only
	// record documented enums and numeric counters, never free-form text.
	diagnostics := response.Get("prompt_cache_diagnostics")
	switch result := diagnostics.Get("type").String(); result {
	case "cache_hit", "cache_miss", "comparison_response_not_found", "unavailable":
		p.outcome = strings.Clone(result)
	default:
		return
	}
	if p.outcome != "cache_miss" {
		return
	}
	switch reason := diagnostics.Get("reason").String(); reason {
	case "model_changed", "prompt_cache_key_changed", "service_tier_changed", "tools_changed",
		"text_format_changed", "reasoning_effort_changed", "verbosity_changed", "context_compacted", "input_changed":
		p.reason = strings.Clone(reason)
	default:
		p.reason = "unknown"
	}
	if n := diagnostics.Get("cache_missed_tokens").Int(); n > 0 {
		p.missed = n
	}
	if n := diagnostics.Get("comparison_reusable_tokens").Int(); n > 0 {
		p.reusable = n
	}
}

// Called only after a successful HTTP or SSE response, once the terminal
// event's usage has been reconciled. The comparison is independent of billing.
func (s *OpenAIGatewayService) recordPromptCacheComparison(c *gin.Context, account *Account, usage *OpenAIUsage) {
	observer := upstreamResponseModelObserverFromContext(c)
	if s == nil || observer == nil || observer.promptCache == nil || account == nil {
		return
	}
	p := observer.promptCache
	observer.promptCache = nil
	if p.responseID == "" || p.accountID != account.ID {
		return
	}
	s.promptCacheComparisons.Store(p.scope, openAICompatSessionResponseBinding{
		ResponseID: p.responseID,
		ExpiresAt:  time.Now().Add(time.Hour),
	})
	if usage == nil {
		usage = &OpenAIUsage{}
	}
	hash := sha256.Sum256([]byte(p.scope))
	logger.FromContext(c.Request.Context()).Info("openai.prompt_cache_diagnostics",
		zap.Int64("account_id", p.accountID),
		zap.String("session_hash", fmt.Sprintf("%x", hash[:12])),
		zap.String("outcome", p.outcome),
		zap.String("reason", p.reason),
		zap.Int64("cache_missed_tokens", p.missed),
		zap.Int64("comparison_reusable_tokens", p.reusable),
		zap.Int("input_tokens", usage.InputTokens),
		zap.Int("cached_tokens", usage.CacheReadInputTokens),
		zap.Int("cache_write_tokens", usage.CacheCreationInputTokens),
		zap.Int("ttl_30m_tokens", usage.CacheCreation30mInputTokens),
		zap.Int("ttl_12h_tokens", usage.CacheCreation12hInputTokens),
	)
}
