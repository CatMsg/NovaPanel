<template>
  <v-dialog v-model="open" max-width="1000" scrollable>
    <template #activator="{ props: trigger }">
      <v-btn v-bind="trigger" variant="tonal" color="primary" prepend-icon="mdi-lan">{{ $t('capture.title') }}</v-btn>
    </template>
    <v-card :loading="busy">
      <v-card-title class="d-flex align-center">
        {{ $t('capture.title') }}<v-spacer />
        <v-btn variant="text" icon="mdi-close" :aria-label="$t('actions.close')" @click="open=false" />
      </v-card-title>
      <v-card-text>
        <p class="mb-4 text-body-2">{{ $t('capture.note') }}</p>
        <v-row dense>
          <v-col cols="12" sm="6"><v-combobox v-model="user" :items="accounts" :label="$t('capture.account')" :disabled="running || busy" density="compact" hide-details /></v-col>
          <v-col cols="6" sm="3"><v-select v-model="seconds" :items="[15,30,60,120,300]" suffix="s" :disabled="running || busy" density="compact" hide-details /></v-col>
          <v-col cols="6" sm="3"><v-select v-model="kib" :items="[64,256,1024,4096]" suffix="KiB" :disabled="running || busy" density="compact" hide-details /></v-col>
        </v-row>
        <v-alert v-if="failed" class="mt-3" type="warning" variant="tonal">{{ $t('failed') }}</v-alert>
        <div class="my-3 d-flex flex-wrap align-center ga-2">
          <v-btn v-if="running" color="warning" :disabled="busy" @click="sync('stop')">{{ $t('capture.stop') }}</v-btn>
          <v-btn v-else color="primary" :disabled="busy || !user?.trim() || !view || view.state !== 'idle'" @click="sync('start')">{{ $t('capture.start') }}</v-btn>
          <v-btn variant="tonal" href="./api/capture.pcap" download :disabled="!view?.count">{{ $t('capture.export') }}</v-btn>
          <v-btn variant="text" :disabled="busy || !view || running || view.state === 'idle'" @click="sync('clear')">{{ $t('capture.clear') }}</v-btn>
          <v-btn variant="text" icon="mdi-refresh" :aria-label="$t('ui.common.refresh')" :disabled="busy" @click="sync()" />
        </div>
        <template v-if="view && view.state !== 'idle'">
          <div class="text-body-2 mb-2">{{ view.user }} · {{ $t('capture.' + view.state) }} <span v-if="running">{{ new Date(view.until).toLocaleTimeString() }}</span> · {{ view.count }} · {{ (view.size/1024).toFixed(1) }} / {{ view.limit/1024 }} KiB</div>
          <v-progress-linear :model-value="100*view.size/view.limit" class="mb-4" />
          <v-text-field v-model="filter" density="compact" clearable hide-details :label="$t('capture.search')" />
          <v-chip v-if="connection" class="mt-2" closable @click:close="connection=''; exchange=0">{{ $t('capture.flow') }} · {{ connection.slice(0,8) }}</v-chip>
          <v-chip v-if="exchange" class="mt-2" closable @click:close="exchange=0">{{ $t('capture.exchange') }} #{{ exchange }}</v-chip>
          <div v-for="(row,index) in rows" :key="index" class="py-2 border-b text-body-2 capture-row">
            <strong>{{ row.protocol || row.network }} {{ row.detail }}</strong>
            <v-btn v-if="row.exchange && !exchange" size="small" variant="tonal" color="primary" @click="connection=row.id; exchange=row.exchange; filter=''">{{ $t('capture.exchange') }} #{{ row.exchange }}</v-btn>
            <span v-if="row.contentLength != null" class="text-medium-emphasis"> · {{ $t('capture.length') }} {{ row.contentLength }} B</span>
            <span v-if="row.hint && row.hint.toLowerCase() !== row.protocol?.toLowerCase()" class="text-medium-emphasis"> · {{ $t('capture.hint') }} {{ row.hint }}</span>
            <v-btn v-if="!connection" variant="text" size="small" color="primary" @click="connection=row.id; filter=''">{{ $t('capture.flow') }} · {{ row.id.slice(0,8) }}</v-btn>
            <div class="text-medium-emphasis">{{ new Date(row.at).toLocaleTimeString() }} · {{ row.network }} · {{ row.source }} {{ row.direction }} {{ row.destination }} {{ row.domain }} · {{ row.bytes }} B</div>
          </div>
        </template>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>
<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import HttpUtils from '@/plugins/httputil'

interface EventRow {
  id: string; exchange?: number; contentLength?: number; hint?: string; at: string; source: string; destination: string; direction: string; network: string
  domain?: string; detail?: string; protocol?: string; bytes: number
}
interface Snapshot {
  user: string; state: string; size: number; limit: number; count: number; until: string; events?: EventRow[]
}
const props = defineProps<{ live: { serverId: string; user?: string }[] }>()
const accounts = computed(() => [...new Set(props.live.filter(s => s.serverId === 'local' && s.user).map(s => s.user as string))])
const open = ref(false)
const user = ref('')
const seconds = ref(60)
const kib = ref(1024)
const busy = ref(false)
const connection = ref('')
const exchange = ref(0)
const filter = ref('')
const view = ref<Snapshot>()
const failed = ref(false)
const running = computed(() => view.value?.state === 'running')
const rows = computed(() => (view.value?.events || []).filter(r =>
  (!connection.value || r.id === connection.value) && (!exchange.value || exchange.value === r.exchange) && [r.id, r.source, r.destination, r.network, r.domain, r.protocol, r.hint, r.detail].join(' ').toLowerCase().includes((filter.value || '').trim().toLowerCase())
).reverse())
let timer: ReturnType<typeof setTimeout> | undefined
async function sync(action = '') {
  if (busy.value || !open.value) return
  clearTimeout(timer)
  busy.value = true
  try {
    const result = action
      ? await HttpUtils.post('api/capture', { action, user: user.value, seconds: seconds.value, kib: kib.value })
      : await HttpUtils.get('api/capture')
    failed.value = !result.success
    if (result.success) {
      view.value = result.obj
      if (result.obj.user) user.value = result.obj.user
      if (action === 'clear' || action === 'start') { filter.value = ''; connection.value = ''; exchange.value = 0 }
    }
  } finally {
    busy.value = false
    if (open.value && running.value && !failed.value) timer = setTimeout(() => sync(), 1500)
  }
}
watch(open, enabled => {
  clearTimeout(timer)
  if (enabled) void sync()
})
onUnmounted(() => { open.value = false; clearTimeout(timer) })
</script>
<style scoped>
.capture-row { overflow-wrap: anywhere; }
</style>
