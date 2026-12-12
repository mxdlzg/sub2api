<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getCacheDiagnosis, type UsageCacheDiagnosis, type UsageCacheSample } from '@/api/admin/usage'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ id: number }>()
defineEmits<{ close: [] }>()
const { t } = useI18n()
const report = ref<UsageCacheDiagnosis | null>(null)
const failed = ref(false)
const controller = new AbortController()

async function load() {
  failed.value = false
  try {
    report.value = await getCacheDiagnosis(props.id, controller.signal)
  } catch {
    if (!controller.signal.aborted) failed.value = true
  }
}

onMounted(load)
onBeforeUnmount(() => controller.abort())

const total = (s: UsageCacheSample) => s.input_tokens + s.cache_read_tokens + s.cache_creation_tokens
const ratio = (s: UsageCacheSample) => total(s) ? (100 * s.cache_read_tokens / total(s)).toFixed(1) + '%' : '—'
const fields = computed(() => {
  if (!report.value) return []
  const { current, previous } = report.value
  function field(label: string, read: (s: UsageCacheSample) => string, compare = false) {
    const now = read(current)
    const before = previous ? read(previous) : '—'
    return { label: t('usage.' + label), now, before, changed: compare && previous && now !== before }
  }
  return [
    field('cacheHitRate', ratio),
    field('cacheDiagnosis.total', s => total(s).toLocaleString()),
    field('cacheDiagnosis.read', s => s.cache_read_tokens.toLocaleString()),
    field('cacheDiagnosis.write', s => s.cache_creation_tokens.toLocaleString()),
    field('cacheDiagnosis.buckets', s => [s.cache_creation_30m_tokens, s.cache_creation_12h_tokens]
      .map(n => n ? n.toLocaleString() : '—').join(' / ')),
    field('cacheDiagnosis.ordinary', s => s.input_tokens.toLocaleString()),
    field('cacheDiagnosis.time', s => formatDateTime(s.created_at)),
    field('cacheDiagnosis.account', s => '#' + s.account_id, true),
    field('cacheDiagnosis.model', s => s.model, true),
    field('cacheDiagnosis.returned', s => s.response_model || '—', true),
    field('cacheDiagnosis.tier', s => s.service_tier || '—', true),
    field('cacheDiagnosis.effort', s => s.reasoning_effort || '—', true),
    field('cacheDiagnosis.transport', s => s.websocket ? 'WebSocket' : 'HTTP', true)
  ]
})

const notes = computed(() => {
  if (!report.value) return []
  const { current: a, previous: b, has_session } = report.value
  const result: string[] = []
  const note = (key: string) => result.push(t('usage.cacheDiagnosis.' + key))
  if (!a.cache_read_tokens && total(a)) note('zero')
  if (a.compaction || b?.compaction) note('compaction')
  if (!b) {
    note(has_session ? 'noPrevious' : 'noSession')
    return result
  }
  const seconds = Math.max(0, Math.floor((Date.parse(a.created_at) - Date.parse(b.created_at)) / 1000))
  const gap = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map(n => String(n).padStart(2, '0')).join(':')
  result.push(t('usage.cacheDiagnosis.gap', { gap }))
  if (a.account_id !== b.account_id) note('route')
  if (a.model !== b.model || (a.response_model && b.response_model && a.response_model !== b.response_model)) note('modelChange')
  if ((a.service_tier && b.service_tier && a.service_tier !== b.service_tier) ||
      (a.reasoning_effort && b.reasoning_effort && a.reasoning_effort !== b.reasoning_effort)) note('settings')
  if (total(a) < total(b)) note('shorter')
  if (a.cache_read_tokens >= b.cache_read_tokens && a.cache_read_tokens > 0 &&
      a.cache_read_tokens * total(b) < b.cache_read_tokens * total(a)) note('growth')
  if ((b.cache_creation_30m_tokens && seconds >= 1800) || (b.cache_creation_12h_tokens && seconds >= 43200)) note('elapsed')
  return result
})
</script>

<template>
  <BaseDialog :show="true" :title="t('usage.cacheDiagnosis.title') + ' · #' + id" width="wide" @close="$emit('close')">
    <div v-if="failed" role="alert" class="text-sm text-red-600">
      {{ t('usage.cacheDiagnosis.failed') }}
      <button class="ml-2 underline" type="button" @click="load">{{ t('usage.cacheDiagnosis.retry') }}</button>
    </div>
    <p v-else-if="!report" role="status" class="text-sm">{{ t('usage.cacheDiagnosis.loading') }}</p>
    <div v-else class="space-y-3 text-sm text-gray-700 dark:text-gray-200">
      <ul class="list-disc space-y-1 rounded-lg bg-sky-50 py-3 pl-7 pr-3 dark:bg-sky-900/20">
        <li v-for="note in notes" :key="note">{{ note }}</li>
      </ul>
      <table class="w-full table-fixed text-right text-xs tabular-nums sm:text-sm">
        <thead>
          <tr>
            <th class="text-left">{{ t('usage.cacheDiagnosis.field') }}</th>
            <th v-if="report.previous">{{ t('usage.cacheDiagnosis.previous') }} #{{ report.previous.id }}</th>
            <th class="text-primary-600 dark:text-primary-400">{{ t('usage.cacheDiagnosis.current') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-gray-700">
          <tr v-for="item in fields" :key="item.label">
            <th scope="row" class="py-1.5 text-left font-normal">{{ item.label }}</th>
            <td v-if="report.previous" class="break-words pl-2 text-gray-500 dark:text-gray-400">{{ item.before }}</td>
            <td class="break-words pl-2 font-medium" :class="{ 'text-amber-600 dark:text-amber-400': item.changed }">{{ item.now }}</td>
          </tr>
        </tbody>
      </table>
      <p class="text-xs leading-relaxed text-gray-500 dark:text-gray-400">{{ t('usage.cacheDiagnosis.limits') }}</p>
    </div>
  </BaseDialog>
</template>
