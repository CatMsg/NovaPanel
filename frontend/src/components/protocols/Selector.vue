<template>
  <v-card subtitle="Selector">
    <v-row>
      <v-col cols="12" sm="6">
        <OutboundMembers :data="data" :tags="tags" selector />
      </v-col>
      <v-col cols="12" sm="6">
        <v-switch v-model="data.interrupt_exist_connections" color="primary" :label="$t('types.lb.interruptConn')" hide-details></v-switch>
      </v-col>
    </v-row>
  </v-card>
</template>

<script setup lang="ts">
import OutboundMembers from '@/components/OutboundMembers.vue'
defineProps(['data', 'tags'])
</script>
