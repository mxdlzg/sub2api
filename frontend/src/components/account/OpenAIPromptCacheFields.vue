<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { OPENAI_PROMPT_CACHE_POLICIES, type OpenAIPromptCacheSettings } from './openaiPromptCache'

defineProps<{ bulk?: boolean }>()
const policy = defineModel<OpenAIPromptCacheSettings['policy']>('policy', { required: true })
const diagnostics = defineModel<OpenAIPromptCacheSettings['diagnostics']>('diagnostics', { required: true })
const { t } = useI18n()
</script>

<template>
  <div class="border-t border-gray-200 pt-4 dark:border-dark-600">
    <label class="block">
      <span class="input-label">{{ t('admin.accounts.openai.promptCache.policy') }}</span>
      <select v-model="policy" class="input" data-testid="openai-prompt-cache-policy">
        <option v-if="bulk" value="">{{ t('admin.accounts.openai.promptCache.unchanged') }}</option>
        <option v-for="value in OPENAI_PROMPT_CACHE_POLICIES" :key="value" :value="value">
          {{ t(`admin.accounts.openai.promptCache.${value}`) }}
        </option>
      </select>
    </label>
    <p v-if="policy === 'mixed'" class="input-hint">{{ t('admin.accounts.openai.promptCache.mixedHint') }}</p>
    <p class="input-hint">{{ t('admin.accounts.openai.promptCache.cost') }}</p>
    <label v-if="bulk" class="mt-3 block">
      <span class="input-label">{{ t('admin.accounts.openai.promptCache.diagnostics') }}</span>
      <select v-model="diagnostics" class="input" data-testid="openai-prompt-cache-diagnostics">
        <option :value="null">{{ t('admin.accounts.openai.promptCache.unchanged') }}</option>
        <option :value="true">{{ t('common.enabled') }}</option>
        <option :value="false">{{ t('common.disabled') }}</option>
      </select>
    </label>
    <label v-else class="mt-3 flex items-center gap-2 text-sm">
      <input
        v-model="diagnostics"
        type="checkbox"
        data-testid="openai-prompt-cache-diagnostics"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-500"
      />
      {{ t('admin.accounts.openai.promptCache.diagnostics') }}
    </label>
    <p class="input-hint">{{ t('admin.accounts.openai.promptCache.diagnosticsHint') }}</p>
  </div>
</template>
