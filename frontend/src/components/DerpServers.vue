<template>
  <div v-for="(entry, i) in servers" :key="i" class="mb-3">
    <div class="d-flex align-center">
      <v-text-field :label="$t('sb6.derp')" :disabled="disabled" :model-value="entry.server"
        @update:model-value="update(i, { server: $event })" />
      <v-btn icon="mdi-delete" variant="text" :aria-label="$t('actions.del')" @click="update(i)" />
    </div>
    <div class="d-flex ga-2">
      <v-text-field v-for="field in ports" :key="field" type="number" min="1" max="65535"
        :disabled="disabled" :label="field === 'server_port' ? 'DERP' : 'STUN'" :model-value="entry[field]"
        @update:model-value="update(i, { [field]: Number($event) || undefined })" />
      <v-text-field label="TLS SNI" :disabled="disabled" :model-value="entry.tls?.server_name"
        @update:model-value="update(i, { tls: { enabled: true, ...entry.tls, server_name: $event || undefined } })" />
    </div>
  </div>
  <v-btn variant="text" :disabled="disabled" @click="update(servers.length, { server: '' })">
    {{ $t('actions.add') }} · DERP
  </v-btn>
</template>
<script setup lang="ts">
import { computed } from 'vue'
type Server = { server: string; server_port?: number; stun_port?: number; tls?: { enabled?: boolean; server_name?: string } }
type Entry = string | Server
const model = defineModel<Entry | Entry[]>()
defineProps<{ disabled?: boolean }>()
const ports = ['server_port', 'stun_port'] as const
const servers = computed(() => {
  const value = model.value
  return (Array.isArray(value) ? value : value == null ? [] : [value]).map(v => typeof v === 'string' ? { server: v } : v)
})
function update(i: number, patch?: Partial<Server>) {
  const list = [...servers.value]
  if (patch) list[i] = { ...list[i], ...patch }
  else list.splice(i, 1)
  model.value = list.length ? list : undefined
}
</script>
