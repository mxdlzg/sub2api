export const OPENAI_PROMPT_CACHE_POLICIES = ['inherit', 'default_30m', 'default_12h', 'force_12h', 'mixed'] as const

// Empty values in the bulk editor leave that field unchanged on every account.
export interface OpenAIPromptCacheSettings {
  policy: (typeof OPENAI_PROMPT_CACHE_POLICIES)[number] | ''
  diagnostics: boolean | null
}

export function readOpenAIPromptCache(extra?: Record<string, unknown>): OpenAIPromptCacheSettings {
  return {
    policy: OPENAI_PROMPT_CACHE_POLICIES.find(value => value === extra?.openai_prompt_cache_policy) ?? 'inherit',
    diagnostics: extra?.openai_prompt_cache_diagnostics === true
  }
}

export function applyOpenAIPromptCache(extra: Record<string, unknown>, settings: OpenAIPromptCacheSettings) {
  if (settings.policy && settings.policy !== 'inherit') {
    extra.openai_prompt_cache_policy = settings.policy
  } else {
    delete extra.openai_prompt_cache_policy
  }
  if (settings.diagnostics) {
    extra.openai_prompt_cache_diagnostics = true
  } else {
    delete extra.openai_prompt_cache_diagnostics
  }
}
