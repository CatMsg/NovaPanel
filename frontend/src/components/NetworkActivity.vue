<template>
  <v-dialog v-model="open" max-width="1080" scrollable>
    <template #activator="{ props: trigger }">
      <v-btn v-bind="trigger" color="primary" variant="tonal" prepend-icon="mdi-history">{{ $t('activity.title') }}</v-btn>
    </template>
    <v-card :loading="loading">
      <v-card-title class="d-flex align-center">
        {{ $t('activity.title') }}<v-spacer />
        <v-btn icon="mdi-refresh" variant="text" :disabled="loading" :aria-label="$t('ui.common.refresh')" @click="refresh" />
        <v-btn icon="mdi-close" variant="text" :aria-label="$t('actions.close')" @click="open = false" />
      </v-card-title>
      <v-card-text>
        <p class="text-body-2 text-medium-emphasis mb-3">{{ $t('activity.note') }}</p>
        <v-row dense>
          <v-col cols="12" sm="4">
            <v-select v-model="days" :items="periods" density="compact" hide-details />
          </v-col>
          <v-col cols="12" sm="8">
            <v-text-field v-model="query" :label="$t('activity.search')" prepend-inner-icon="mdi-magnify" clearable hide-details density="compact" />
          </v-col>
        </v-row>
        <v-alert v-if="error" class="mt-3" variant="tonal" type="warning">{{ error }}</v-alert>
        <p v-if="days" class="text-caption mt-3">{{ $t('activity.limit') }}</p>
        <v-row dense class="my-3">
          <v-col v-for="group in groups" :key="group.title" cols="12" sm="6">
            <v-card variant="tonal" class="pa-4 h-100">
              <strong>{{ group.title }}</strong>
              <div v-for="item in group.items" :key="item.name" class="mt-2">
                <div class="d-flex ga-2 text-body-2">
                  <span class="text-truncate" :title="item.name">{{ item.name }}</span>
                  <v-spacer /><span class="text-no-wrap" dir="ltr">{{ item.count }} × · {{ format(item.bytes) }}</span>
                </div>
                <v-progress-linear color="primary" rounded height="4" :model-value="100 * item.bytes / Math.max(1, group.items[0].bytes)" />
              </div>
            </v-card>
          </v-col>
        </v-row>
        <div class="d-flex align-center ga-3 mb-2">
          <strong>{{ $t('activity.timeline') }} · {{ filtered.length }}</strong>
          <v-spacer /><span dir="ltr">↑ {{ format(up) }}　↓ {{ format(down) }}</span>
        </div>
        <p v-if="!loading && !filtered.length">{{ $t('noData') }}</p>
        <article v-for="row in pageRows" :key="row.serverId + ':' + row.id" class="py-3 border-b">
          <div class="d-flex align-center flex-wrap ga-2">
            <v-chip size="small" :color="row.kind === 'service' ? 'primary' : row.kind === 'unknown' ? undefined : 'secondary'">{{ row.app }}</v-chip>
            <strong class="activity-text" dir="ltr">{{ row.host || row.destination }}</strong>
            <span class="text-caption">{{ row.network.toUpperCase() }} {{ row.protocol?.toUpperCase() }}</span>
            <v-spacer /><span class="text-body-2" dir="ltr">↑ {{ format(row.upload) }}　↓ {{ format(row.download) }}</span>
          </div>
          <div class="text-body-2 activity-text mt-1">
            {{ new Date(row.startedAt).toLocaleString() }} · {{ duration(row) }} · {{ row.serverName }} · {{ row.user || '—' }} · {{ row.sourceIp || '—' }}
            · {{ row.inbound || '—' }} → {{ row.outbound || '—' }} · {{ row.destination }}
          </div>
          <div v-if="row.method" class="text-body-2 activity-text mt-1" dir="ltr">
            <strong>{{ row.method }}</strong> {{ row.target }} <span v-if="row.status">→ {{ row.status }} {{ row.media }}</span>
          </div>
        </article>
        <v-pagination v-if="filtered.length > 20" v-model="page" :length="Math.ceil(filtered.length / 20)" :total-visible="5" />
      </v-card-text>
    </v-card>
  </v-dialog>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { i18n } from '@/locales'
import HttpUtils from '@/plugins/httputil'
import { activityHost, classifyActivity, ranking, type ActivityRow } from '@/utils/networkActivity'

const props = defineProps<{ live: ActivityRow[]; format: (n: number) => string; failures: string[] }>()
const emit = defineEmits<{ refresh: [] }>()
const t = i18n.global.t
const open = ref(false)
const query = ref('')
const page = ref(1)
const days = ref(0)
const history = ref<ActivityRow[]>([])
const loading = ref(false)
const warning = ref('')
const error = computed(() => days.value ? warning.value : props.failures.join(' · '))
const periods = computed(() => ['pages.sessions', 'client.lastDay', 'client.lastWeek', 'client.lastMonth'].map((key, i) => ({ title: t(key), value: [0, 1, 7, 30][i] })))
const filtered = computed(() => {
  if (!open.value) return []
  const text = (query.value || '').trim().toLowerCase()
  return (days.value ? history.value : props.live).map(row => {
    const host = activityHost(row)
    const result = classifyActivity(row)
    const app = result.name || (result.kind === 'probe' ? t('activity.probe') : t('unknown'))
    return { ...row, host, app, kind: result.kind }
  }).filter(row => !text || [row.app, row.host, row.target, row.destination, row.user, row.serverName, row.protocol, row.network, row.sourceIp, row.method, row.status, row.media].join(' ').toLowerCase().includes(text))
})
const groups = computed(() => [
  { title: t('activity.apps'), items: ranking(filtered.value, row => row.app) },
  { title: t('activity.sites'), items: ranking(filtered.value, row => row.host || t('unknown')) },
])
const up = computed(() => filtered.value.reduce((v, row) => v + row.upload, 0))
const down = computed(() => filtered.value.reduce((v, row) => v + row.download, 0))
const pageRows = computed(() => filtered.value.slice((page.value - 1) * 20, page.value * 20))
function duration(row: ActivityRow) {
  const end = row.endedAt ? Date.parse(row.endedAt) : Date.now()
  return Math.max(0, Math.round((end - Date.parse(row.startedAt)) / 1000)) + ' s'
}
let generation = 0
async function refresh() {
  const id = ++generation
  loading.value = false
  warning.value = ''
  history.value = []
  if (!open.value) return
  if (!days.value) return emit('refresh')
  loading.value = true
  try {
    const result = await HttpUtils.get('api/network-activity', { days: days.value })
    if (id !== generation) return
    if (!result.success || !Array.isArray(result.obj?.sessions)) throw new Error()
    history.value = result.obj.sessions
    const failed = Object.keys(result.obj.errors || {})
    if (failed.length) warning.value = t('ui.sessions.partialFailure') + ' · ' + failed.join(', ')
  } catch {
    if (id === generation) warning.value = t('failed')
  } finally {
    if (id === generation) loading.value = false
  }
}
watch([days, open], () => { page.value = 1; void refresh() })
watch(query, () => { page.value = 1 })
watch(() => filtered.value.length, n => { page.value = Math.min(page.value, Math.max(1, Math.ceil(n / 20))) })
</script>
<style scoped>
.activity-text { overflow-wrap: anywhere; }
</style>
