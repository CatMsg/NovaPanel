<template>
  <div v-for="(member, index) in members" :key="index" class="d-flex align-center mb-2">
    <div class="flex-grow-1">
      <OutboundRef :model-value="member" :items="tags" :label="$t('objects.outbound')"
        @update:model-value="value => replace(index, value)" />
    </div>
    <v-btn variant="text" icon="mdi-delete" :aria-label="$t('actions.del')" @click="replace(index)" />
  </div>
  <v-select :key="members.length" :label="$t('actions.add') + ' · ' + $t('objects.outbound')"
    :items="tags" hide-details @update:model-value="value => value && replace(members.length, value)" />
  <v-select v-if="selector" class="mt-3" :model-value="data.default" :items="choices"
    :label="$t('types.lb.defaultOut')" clearable hide-details
    @update:model-value="setDefault" />
</template>
<script setup lang="ts">
import { computed } from 'vue'
import OutboundRef from './OutboundRef.vue'
import { describeRef, sameRef, type OutboundRef as RefValue } from '@/types/outboundReference'
const props = defineProps<{ data: { outbounds?: RefValue[]; default?: RefValue }; tags: string[]; selector?: boolean }>()
const members = computed(() => props.data.outbounds ?? [])
const choices = computed(() => members.value.map(value => ({ title: describeRef(value), value })))
function setDefault(value?: RefValue) {
  if (value) props.data.default = value
  else delete props.data.default
}
function replace(index: number, value?: RefValue) {
  const next = [...members.value]
  if (value) next[index] = value
  else next.splice(index, 1)
  props.data.outbounds = next
  if (!next.some(member => sameRef(member, props.data.default))) setDefault()
}
</script>
