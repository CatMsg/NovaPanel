<template>
  <v-select :model-value="tag" :items="items" :label="label" :clearable="clearable" hide-details
    @update:model-value="model = $event || undefined" />
  <v-select v-if="peers.length" class="mt-2" :model-value="options?.peer" :items="peers"
    label="WireGuard · peer" clearable hide-details
    @update:model-value="model = withRefOption(tag, 'peer', $event)" />
  <v-text-field v-else-if="endpoint?.type === 'tailscale'" class="mt-2" :model-value="options?.exit_node"
    :label="$t('types.ts.exitNode')" clearable hide-details
    @update:model-value="model = withRefOption(tag, 'exit_node', $event)" />
</template>

<script setup lang="ts">
import { computed } from 'vue'
import Data from '@/store/modules/data'
import { refTag, withRefOption, type OutboundRef } from '@/types/outboundReference'
import type { WgPeer } from '@/types/endpoints'

defineProps<{ items: string[]; label: string; clearable?: boolean }>()
const model = defineModel<OutboundRef>()
const tag = computed(() => refTag(model.value))
const options = computed(() => typeof model.value === 'object' ? model.value : undefined)
const endpoint = computed(() => Data().endpoints?.find(e => e.tag === tag.value))
const peers = computed(() => {
  const e = endpoint.value
  if (e?.type !== 'wireguard' || !('peers' in e)) return []
  return (e.peers ?? []).flatMap((peer: WgPeer) => peer.tag ? [peer.tag] : [])
})
</script>
