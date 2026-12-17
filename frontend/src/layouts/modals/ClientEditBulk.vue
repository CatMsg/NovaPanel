<template>
  <v-dialog transition="dialog-bottom-transition" width="800">
    <v-card class="rounded-lg">
      <v-card-title>
        {{ $t('actions.editbulk') }}
      </v-card-title>
      <v-divider></v-divider>
      <v-card-text style="padding: 0 16px; overflow-y: scroll;">
        <v-container style="padding: 0;">
          <v-card :subtitle="$t('actions.action')" class="mb-4">
            <v-card-text>
              <v-row>
                <v-col cols="12" sm="6" md="4">
                  <v-select
                    v-model="actionMode"
                    :items="actionModes"
                    :label="$t('actions.action')"
                    hide-details
                    @update:model-value="onActionChange"
                  ></v-select>
                </v-col>
              </v-row>
              <v-row v-if="actionMode === 'change_limits'">
                <v-col cols="12" sm="6" md="4">
                  <v-text-field
                    v-model.number="editData.addDays"
                    type="number"
                    :label="$t('bulk.addDays')"
                    :suffix="$t('date.d')"
                    hide-details
                  ></v-text-field>
                </v-col>
                <v-col cols="12" sm="6" md="4">
                  <v-text-field
                    v-model.number="editData.addVolume"
                    type="number"
                    :label="$t('bulk.addVolume')"
                    :suffix="$t('stats.GB')"
                    hide-details
                  ></v-text-field>
                </v-col>
                <v-col cols="12" sm="6" md="4">
                  <v-switch
                    v-model="editData.enableIfEligible"
                    :label="$t('bulk.enableIfEligible')"
                    color="primary"
                    hide-details
                  ></v-switch>
                </v-col>
                <v-col cols="12" sm="6" md="4">
                  <v-text-field
                    v-model.number="editData.uploadLimit"
                    type="number"
                    min="0"
                    step="0.1"
                    clearable
                    :label="$t('client.uploadLimit')"
                    suffix="Mbps"
                    :hint="$t('client.bulkRateLimitHint')"
                    persistent-hint
                  ></v-text-field>
                </v-col>
                <v-col cols="12" sm="6" md="4">
                  <v-text-field
                    v-model.number="editData.downloadLimit"
                    type="number"
                    min="0"
                    step="0.1"
                    clearable
                    :label="$t('client.downloadLimit')"
                    suffix="Mbps"
                    :hint="$t('client.bulkRateLimitHint')"
                    persistent-hint
                  ></v-text-field>
                </v-col>
              </v-row>
              <v-row v-if="actionMode === 'add_inbounds' || actionMode === 'remove_inbounds'">
                <v-col cols="12" sm="8">
                  <v-select
                    v-model="editData.inboundTags"
                    :items="inboundTags"
                    :label="$t('client.inboundTags')"
                    multiple
                    chips
                    hide-details
                  ></v-select>
                </v-col>
              </v-row>
            </v-card-text>
          </v-card>

          <!-- Section two: Clients (like init users in Inbound modal) -->
          <Users :clients="clients" :data="selectedClients" />
        </v-container>
      </v-card-text>
      <v-card-actions>
        <v-spacer></v-spacer>
        <v-btn
          color="primary"
          variant="outlined"
          @click="closeModal"
        >
          {{ $t('actions.close') }}
        </v-btn>
        <v-btn
          color="primary"
          variant="tonal"
          :loading="loading"
          :disabled="loading || getTargetClients().length === 0"
          @click="saveChanges"
        >
          {{ $t('actions.save') }}
        </v-btn>
      </v-card-actions>
    </v-card>
  </v-dialog>
</template>

<script lang="ts">
import Users from '@/components/Users.vue'
import { i18n } from '@/locales'
import Data from '@/store/modules/data';
import type { Client } from '@/types/clients'
import { newBulkClientEdit, prepareBulkClientEdits } from '@/utils/clientBulkEdit'

export default {
  props: ['visible', 'clients', 'inboundTags'],
  emits: ['close'],
  components: { Users },
  data() {
    return {
      loading: false,
      actionMode: 'change_limits',
      actionModes: [
        { title: i18n.global.t('bulk.changeLimits'), value: 'change_limits' },
        { title: i18n.global.t('bulk.addInbounds'), value: 'add_inbounds' },
        { title: i18n.global.t('bulk.removeInbounds'), value: 'remove_inbounds' },
        { title: i18n.global.t('actions.delbulk'), value: 'delete_bulk' },
      ],
      editData: newBulkClientEdit(),
      selectedClients: {
        model: 'none',
        values: [] as any[],
      },
    }
  },
  methods: {
    onActionChange() {
      this.editData.inboundTags = []
    },
    closeModal() {
      this.$emit('close')
    },
    getTargetClients(): Client[] {
      const clients = this.clients ?? []
      switch (this.selectedClients.model) {
        case 'all':
          return clients
        case 'group':
          return clients
            .filter((c: any) => this.selectedClients.values.includes(c.group))
        case 'client':
          return clients.filter((c: any) => this.selectedClients.values.includes(c.id))
        default:
          return []
      }
    },
    async saveChanges() {
      if (this.loading) return
      const targets = this.getTargetClients()
      if (!targets.length) return
      this.loading = true
      try {
        const success = this.actionMode === 'delete_bulk'
          ? await Data().save("clients", "delbulk", targets.map(client => client.id))
          : await Data().save("clients", "editbulk", prepareBulkClientEdits(targets, this.actionMode, this.editData))
        if (success) this.closeModal()
      } finally {
        this.loading = false
      }
    },
  },
  watch: {
    visible(newVal) {
      if (newVal) {
        this.actionMode = 'change_limits'
        this.editData = newBulkClientEdit()
        this.selectedClients = { model: 'none', values: [] }
      }
    },
  },
}
</script>
