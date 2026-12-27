<template>
  <v-dialog v-model="open" max-width="760" scrollable>
    <template v-if="aggregate" #activator="{ props: trigger }">
      <v-btn v-bind="trigger" variant="tonal" size="small" color="primary" prepend-icon="mdi-download-outline">
        {{ $t(aggregate ? 'pulls.sharedTitle' : 'pulls.title') }}
      </v-btn>
    </template>
    <v-card :loading="loading">
      <v-card-title class="d-flex align-center">
        <span class="text-truncate">{{ $t(aggregate ? 'pulls.sharedTitle' : 'pulls.title') }}<template v-if="name"> · {{ name }}</template></span>
        <v-spacer />
        <v-btn icon="mdi-refresh" variant="text" :disabled="loading || saving" :aria-label="$t('ui.common.refresh')" @click="load()" />
        <v-btn icon="mdi-close" variant="text" :aria-label="$t('actions.close')" @click="open = false" />
      </v-card-title>
      <v-card-text>
        <p class="text-body-2 text-medium-emphasis mb-3">{{ $t('pulls.hint') }}</p>
        <p v-if="details?.auto" class="text-caption mb-2">{{ $t('pulls.auto') }}</p>
        <v-alert v-if="aggregate" type="info" variant="tonal" density="compact" class="mb-3">{{ $t('pulls.shared') }}</v-alert>
        <div v-if="aggregateURL" class="mb-3">
          <v-btn color="primary" variant="tonal" size="small" prepend-icon="mdi-content-copy" @click="$emit('copy', aggregateURL)">{{ $t('pulls.copyAggregate') }}</v-btn>
          <p class="text-caption mt-1">{{ $t('pulls.aggregateHint') }}</p>
        </div>
        <v-alert v-if="failed" type="error" variant="tonal">{{ $t('failed') }}</v-alert>
        <v-card v-if="activity" variant="tonal" color="primary" class="pa-3 mb-3">
          <div class="d-flex ga-3 flex-wrap">
            <strong>{{ $t('pulls.active') }} · {{ activity.connections }}</strong>
            <span dir="ltr">↑ {{ bytes(activity.up) }}　↓ {{ bytes(activity.down) }}</span>
          </div>
          <div class="text-caption">{{ $t('pulls.account') }}</div>
          <div class="d-flex ga-2 flex-wrap mt-1">
            <v-chip v-for="(count, ip) in activity.sources" :key="ip" size="small" dir="ltr">{{ ip }} × {{ count }}</v-chip>
          </div>
        </v-card>
        <v-switch v-if="activity && !aggregate" color="primary" density="compact" class="mb-3"
          :label="$t('activity.record')" :model-value="activity.recording" :hint="$t('activity.notice')" persistent-hint
          :disabled="loading || saving" @update:model-value="record" />
        <v-tabs v-model="tab" color="primary" class="mb-3">
          <v-tab value="summary">{{ $t('pulls.summary') }}</v-tab>
          <v-tab value="history">{{ $t('pulls.history') }}</v-tab>
        </v-tabs>
        <template v-if="tab === 'summary'">
          <p v-if="!failed && !rows.length && !loading">{{ $t('pulls.empty') }}</p>
          <v-card v-for="row in rows" :key="row.app" variant="outlined" class="mb-3 pa-4">
            <div class="d-flex align-center flex-wrap ga-2">
              <strong dir="auto">{{ row.app === 'unknown' ? $t('unknown') : row.app }} {{ row.version }}</strong>
              <span v-if="row.os" class="text-body-2">{{ row.os }}</span>
              <v-chip size="small" color="primary">{{ row.format.toUpperCase() }}</v-chip>
              <v-spacer />
              <span class="text-body-2">{{ $t('pulls.count') }} · {{ row.pulls }}</span>
            </div>
            <dl class="pull-info mt-3">
              <div><dt>{{ $t('pulls.ip') }}</dt><dd dir="ltr">{{ row.ip || '—' }}{{ row.viaCF ? ' · CF' : '' }}</dd></div>
              <div><dt>{{ $t('pulls.first') }}</dt><dd>{{ stamp(row.firstAt) }}</dd></div>
              <div><dt>{{ $t('pulls.last') }}</dt><dd>{{ stamp(row.lastAt) }}</dd></div>
            </dl>
            <div v-if="row.geo" class="text-body-2 mt-2">{{ row.geo }}</div>
          </v-card>
        </template>
        <template v-else>
          <p class="text-caption mb-2">{{ $t('pulls.change') }}</p>
          <p v-if="!failed && !events.length && !loading">{{ $t('noData') }}</p>
          <div v-for="e in events" :key="e.id" class="py-3 border-b">
            <div class="d-flex flex-wrap align-center ga-2">
              <strong>{{ e.app === 'unknown' ? $t('unknown') : e.app }}</strong>
              <span :class="{ 'text-warning': e.versionChanged }">{{ e.versionChanged ? '↻ ' : '' }}{{ e.version }}</span>
              <v-chip size="x-small">{{ e.format.toUpperCase() }}</v-chip>
              <v-spacer /><time class="text-caption">{{ stamp(e.at) }}</time>
            </div>
            <div class="d-flex flex-wrap ga-3 text-body-2 mt-1">
              <span dir="ltr" :class="{ 'text-warning': e.ipChanged }">{{ e.ipChanged ? '↻ ' : '' }}{{ e.ip || '—' }}{{ e.viaCF ? ' · CF' : '' }}</span>
              <span :class="{ 'text-warning': e.osChanged }">{{ e.osChanged ? '↻ ' : '' }}{{ e.os || $t('unknown') }}</span>
            </div>
            <div v-if="e.geo" class="text-body-2 mt-1">{{ e.geo }}</div>
          </div>
          <v-btn v-if="next" block variant="text" :disabled="loading" @click="load(next)">{{ $t('pulls.more') }}</v-btn>
          <div v-if="details && !details.auto && (!details.cityDB || !details.asnDB)" class="mt-3 text-caption">
            {{ $t('pulls.missing') }} · {{ [!details.cityDB && 'City', !details.asnDB && 'ASN'].filter(Boolean).join(' / ') }}
          </div>
        </template>
        <a v-if="details?.dbip" href="https://db-ip.com" rel="noreferrer" target="_blank" class="text-caption">IP Geolocation by DB-IP</a>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import HttpUtils from '@/plugins/httputil'
import Data from '@/store/modules/data'
import { appendUrlPathSegment } from '@/utils/url'
import { locale } from '@/locales'

interface Pull {
  geo: string
  os: string
  viaCF: boolean
  app: string
  version: string
  ip: string
  format: string
  pulls: number
  firstAt: number
  lastAt: number
}
const props = defineProps<{ id?: number; name?: string; aggregate?: boolean }>()
const open = defineModel<boolean>({ default: false })
interface PullEvent extends Pick<Pull, 'app' | 'version' | 'ip' | 'format'> {
  id: number; at: number; os: string; viaCF: boolean; geo: string
  ipChanged: boolean; versionChanged: boolean; osChanged: boolean
}
defineEmits<{ copy: [url: string] }>()
interface Details {
  aggregateTag?: string
  auto: boolean; summary: Pull[]; events: PullEvent[]; next: number; cityDB: boolean; asnDB: boolean; dbip: boolean
  activity?: { recording: boolean; up: number; down: number; connections: number; sources: Record<string, number> }
}
const tab = ref('summary')
const details = ref<Details>()
const aggregateURL = computed(() => props.id && details.value?.aggregateTag && Data().subMode === 'master'
  ? appendUrlPathSegment(Data().subAggregateURI ?? '', details.value.aggregateTag)
  : '')
const rows = computed(() => details.value?.summary ?? [])
const events = computed(() => details.value?.events ?? [])
const next = computed(() => details.value?.next ?? 0)
const activity = computed(() => details.value?.activity)
function bytes(n: number) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let i = 0
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++ }
  return n.toFixed(i ? 2 : 0) + ' ' + units[i]
}
const loading = ref(false)
const failed = ref(false)
const stamp = (seconds: number) => new Date(seconds * 1000).toLocaleString(locale)
const saving = ref(false)
async function record(enabled: boolean | null) {
  if (!props.id || !activity.value || saving.value) return
  saving.value = true
  const id = props.id
  try {
    const result = await HttpUtils.post('api/activity-recording', { id, enabled: !!enabled })
    if (id !== props.id || !open.value) return
    if (!result.success) throw new Error()
    if (activity.value) activity.value.recording = !!result.obj
    failed.value = false
  } catch {
    if (id === props.id) failed.value = true
  } finally {
    saving.value = false
  }
}
let sequence = 0
async function load(before = 0) {
  const current = ++sequence
  loading.value = true
  failed.value = false
  try {
    const msg = await HttpUtils.get('api/subscription-access', { ...(props.aggregate ? { scope: 'aggregate' } : { id: props.id }), ...(before ? { before } : {}) })
    if (current !== sequence) return
    if (!msg.success || !Array.isArray(msg.obj?.summary) || !Array.isArray(msg.obj?.events)) throw new Error()
    details.value = before ? { ...msg.obj, events: [...events.value, ...msg.obj.events] } : msg.obj
  } catch {
    if (current === sequence) failed.value = true
  } finally {
    if (current === sequence) loading.value = false
  }
}
watch([open, () => props.id], () => {
  sequence++
  details.value = undefined
  tab.value = 'summary'
  if (open.value) void load()
}, { immediate: true })
</script>

<style scoped>
.pull-info { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 12px; }
.pull-info dt { font-size: 0.8rem; opacity: 0.75; }
.pull-info dd { font-size: 0.9rem; overflow-wrap: anywhere; }
</style>
