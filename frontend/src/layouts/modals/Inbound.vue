<template>
  <v-dialog transition="dialog-bottom-transition" width="800" @after-enter="updateData(id)">
    <v-card class="rounded-lg modal-shell" :loading="loading">
      <v-card-title class="modal-shell__title">
        <div class="modal-shell__topline">
          <v-chip size="small" variant="tonal" color="primary" class="modal-shell__badge">
            {{ $t('objects.inbound') }}
          </v-chip>
          <v-chip size="small" variant="tonal" color="secondary" class="modal-shell__badge modal-shell__badge--soft">
            {{ $t('actions.' + title) }}
          </v-chip>
        </div>
        {{ $t('actions.' + title) + " " + $t('objects.inbound') }}
      </v-card-title>
      <v-divider></v-divider>
      <v-skeleton-loader
          class="mx-auto border"
          width="95%"
          type="card, text, divider, list-item-two-line"
          v-if="loading"
        ></v-skeleton-loader>
      <v-card-text style="padding: 0 16px; overflow-y: scroll;">
        <v-container style="padding: 0;" :hidden="loading">
          <v-row>
            <v-col cols="12" sm="6" md="4">
              <v-select
              hide-details
              :label="$t('type')"
              :items="Object.keys(inTypes).map((key,index) => ({title: key, value: Object.values(inTypes)[index]}))"
              v-model="inbound.type"
              @update:modelValue="changeType">
              </v-select>
            </v-col>
            <v-col cols="12" sm="6" md="4">
              <v-text-field v-model="inbound.tag" :label="$t('objects.tag')" hide-details></v-text-field>
            </v-col>
            <v-col cols="12">
              <v-switch
                v-model="inbound.exclude_from_sub"
                color="warning"
                density="compact"
                hide-details
                inset
              >
                <template #label>
                  <span class="subscription-visibility__label">
                    <strong>{{ $t('in.hideFromSubscriptions') }}</strong>
                    <small>{{ $t('in.hideFromSubscriptionsHint') }}</small>
                  </span>
                </template>
              </v-switch>
            </v-col>
          </v-row>
          <v-row v-if="inbound.type == inTypes.VLESS">
            <v-col cols="12" sm="6" md="4">
              <v-select
                v-model="vlessFlow"
                :disabled="vlessUsesTransport"
                :hint="vlessUsesTransport ? $t('ui.inboundForm.visionTransportHint') : ''"
                :persistent-hint="vlessUsesTransport"
                :hide-details="!vlessUsesTransport"
                :label="$t('types.vless.flow')"
                :items="vlessFlowOptions">
              </v-select>
            </v-col>
          </v-row>
          <v-tabs
            v-if="HasInData.includes(inbound.type) && inbound.type != inTypes.Masque"
            v-model="side"
            density="compact"
            fixed-tabs
            align-tabs="center"
          >
            <v-tab value="s">{{ $t('in.sSide') }}</v-tab>
            <v-tab value="c">{{ $t('in.cSide') }}</v-tab>
          </v-tabs>
          <v-alert
            v-if="inbound.type == inTypes.HTTP && httpIssue"
            class="mt-3"
            type="error"
            variant="tonal"
          >
            {{ $t(`types.http.errors.${httpIssue}`) }}
          </v-alert>
          <v-window v-model="side" style="margin-top: 10px;">
            <v-window-item value="s">
              <Listen :data="inbound" :inTags="inTags" v-if="inbound.type != inTypes.Tun" />
              <HttpInbound v-if="inbound.type == inTypes.HTTP" :data="inbound" :tlsConfigs="tlsConfigs" />
              <Direct v-if="inbound.type == inTypes.Direct" :data="inbound" />
              <Shadowsocks v-if="inbound.type == inTypes.Shadowsocks" direction="in" :data="inbound" />
              <Hysteria v-if="inbound.type == inTypes.Hysteria" direction="in" :data="inbound" />
              <Hysteria2 v-if="inbound.type == inTypes.Hysteria2" direction="in" :data="inbound" />
              <Naive v-if="inbound.type == inTypes.Naive" direction="in" :data="inbound" />
              <ShadowTls v-if="inbound.type == inTypes.ShadowTLS" direction="in" :data="inbound" />
              <Tuic v-if="inbound.type == inTypes.TUIC" direction="in" :data="inbound" />
              <Tun v-if="inbound.type == inTypes.Tun" :data="inbound" />
              <AnyTls v-if="inbound.type == inTypes.AnyTls" :data="inbound" direction="in" />
              <Mieru v-if="inbound.type == inTypes.Mieru" :data="inbound" />
              <Masque v-if="inbound.type == inTypes.Masque" :data="inbound" />
              <Snell v-if="inbound.type == inTypes.Snell" :data="inbound" />
              <Users v-if="hasUser" :clients="clients" :data="initUsers" />
              <InTls v-if="HasTls.includes(inbound.type)"  :inbound="inbound" :tlsConfigs="tlsConfigs" :tls_id="inbound.tls_id" />
              <v-expansion-panels
                v-if="inbound.type == inTypes.TProxy || (!externalInbound && Object.hasOwn(inbound, 'transport')) || MuxAvailable.includes(inbound.type)"
                class="inbound-advanced"
                variant="accordion"
              >
                <v-expansion-panel value="advanced">
                  <v-expansion-panel-title>
                    <div>
                      <strong>{{ $t('ui.inboundForm.advanced') }}</strong>
                      <div class="inbound-advanced__hint">{{ $t('ui.inboundForm.advancedHint') }}</div>
                    </div>
                  </v-expansion-panel-title>
                  <v-expansion-panel-text>
                    <TProxy v-if="inbound.type == inTypes.TProxy" :inbound="inbound" />
                    <Transport v-if="!externalInbound && Object.hasOwn(inbound, 'transport')" :data="inbound" />
                    <Multiplex v-if="MuxAvailable.includes(inbound.type)" direction="in" :data="inbound" />
                  </v-expansion-panel-text>
                </v-expansion-panel>
              </v-expansion-panels>
            </v-window-item>
            <v-window-item v-if="!externalInbound" value="c">
              <OutJsonVue :inData="inbound" :type="inbound.type" />
              <Multiplex v-if="Object.hasOwn(inbound,'multiplex')" direction="out" :data="inbound.out_json" />
              <Dial v-if="inbound.out_json" :dial="inbound.out_json" mode="client" />
              <v-card>
                <v-card-text>
                  <v-card-subtitle>{{ $t('in.multiDomain') }}
                    <v-chip color="primary" density="compact" variant="elevated" @click="add_addr"><v-icon icon="mdi-plus" /></v-chip>
                  </v-card-subtitle>
                  <template v-for="addr,index in inbound.addrs" :key="index">
                    {{ $t('in.addr') }} #{{ (index+1) }} <v-icon icon="mdi-delete" color="error" @click="inbound.addrs?.splice(index,1)" />
                    <v-divider></v-divider>
                    <AddrVue :addr="addr" :hasTls="HasTls.includes(inbound.type)" />
                  </template>
                </v-card-text>
              </v-card>
            </v-window-item>
          </v-window>
        </v-container>
      </v-card-text>
      <v-card-actions class="modal-shell__actions">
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
          :disabled="!validate"
          @click="saveChanges"
        >
          {{ $t('actions.save') }}
        </v-btn>
      </v-card-actions>
    </v-card>
  </v-dialog>
</template>

<script lang="ts">
import { InTypes, createInbound, Addr, ShadowTLS, type VLESS } from '@/types/inbounds'
import RandomUtil from '@/plugins/randomUtil'
import Dial from '@/components/Dial.vue'
import Listen from '@/components/Listen.vue'
import HttpInbound from '@/components/protocols/HttpInbound.vue'
import Direct from '@/components/protocols/Direct.vue'
import Users from '@/components/Users.vue'
import Shadowsocks from '@/components/protocols/Shadowsocks.vue'
import Hysteria from '@/components/protocols/Hysteria.vue'
import Hysteria2 from '@/components/protocols/Hysteria2.vue'
import Naive from '@/components/protocols/Naive.vue'
import ShadowTls from '@/components/protocols/ShadowTls.vue'
import Tuic from '@/components/protocols/Tuic.vue'
import Tun from '@/components/protocols/Tun.vue'
import AnyTls from '@/components/protocols/AnyTls.vue'
import Mieru from '@/components/protocols/Mieru.vue'
import Masque from '@/components/protocols/Masque.vue'
import Snell from '@/components/protocols/Snell.vue'
import InTls from '@/components/tls/InTLS.vue'
import TProxy from '@/components/protocols/TProxy.vue'
import Multiplex from '@/components/Multiplex.vue'
import Transport from '@/components/Transport.vue'
import AddrVue from '@/components/Addr.vue'
import OutJsonVue from '@/components/OutJson.vue'
import Data from '@/store/modules/data'
import { push } from 'notivue'
import { httpInboundIssue, synchronizeHttpInboundClientVersion } from '@/utils/httpVersions'
export default {
  props: ['visible', 'id', 'inTags', 'tlsConfigs'],
  emits: ['close'],
  data() {
    return {
      inbound: createInbound("direct",{ id:0, "tag": "" }),
      title: "add",
      loading: false,
      side: "s",
      inTypes: InTypes,
      inboundWithUsers: ['mixed', 'socks', 'http', 'shadowsocks', 'vmess', 'trojan', 'naive', 'hysteria', 'shadowtls', 'tuic', 'hysteria2', 'vless', 'anytls', 'mieru', 'masque', 'snell'],
      initUsers: {
        model: 'all',
        values: <any>[],
      },
      HasInData: [
        InTypes.SOCKS,
        InTypes.HTTP,
        InTypes.Mixed,
        InTypes.Shadowsocks,
        InTypes.VMess,
        InTypes.ShadowTLS,
        InTypes.Trojan,
        InTypes.Hysteria,
        InTypes.VLESS,
        InTypes.AnyTls,
        InTypes.TUIC,
        InTypes.Hysteria2,
        InTypes.Naive,
        InTypes.Mieru,
        InTypes.Masque,
        InTypes.Snell,
      ],
      HasTls: [
        InTypes.HTTP,
        InTypes.VMess,
        InTypes.Trojan,
        InTypes.Naive,
        InTypes.Hysteria,
        InTypes.TUIC,
        InTypes.Hysteria2,
        InTypes.VLESS,
        InTypes.AnyTls,
      ],
      MuxAvailable: [
        InTypes.VLESS,
        InTypes.VMess,
        InTypes.Trojan,
        InTypes.Shadowsocks,
      ],
      OnlyTLS: [InTypes.Hysteria, InTypes.Hysteria2, InTypes.TUIC, InTypes.Naive, InTypes.AnyTls],
    }
  },
  methods: {
    async loadData(id: number) {
      this.loading = true
      const inboundArray = await Data().loadInbounds([id])
      this.inbound = inboundArray[0]
      if (this.HasInData.includes(this.inbound.type) && this.inbound.out_json == null) {
        this.inbound.out_json = {}
      }
      this.loading = false
    },
    updateData(id: number) {
      if (id > 0) {
        this.loadData(id)
        this.title = "edit"
      }
      else {
        const port = RandomUtil.randomIntRange(10000, 60000)
        this.inbound = createInbound("direct",{ id: 0, tag: "direct-"+port ,listen: "::", listen_port: port })
        if (this.HasInData.includes(this.inbound.type)){
          this.inbound.addrs = []
          this.inbound.out_json = {}
        } else {
          delete this.inbound.addrs
          delete this.inbound.out_json
        }
        this.title = "add"
        this.loading = false
      }
      this.side = "s"
      this.initUsers = {
        model: 'all',
        values: [],
      }
    },
    changeType() {
      if (!this.inbound.listen_port) this.inbound.listen_port = RandomUtil.randomIntRange(10000, 60000)
      // Tag change only in add inbound
      const tag = this.$props.id > 0 ? this.inbound.tag : this.inbound.type + "-" + this.inbound.listen_port
      // Use previous data
      const prevConfig = {
        id: this.inbound.id,
        tag,
        listen: this.inbound.listen?? "::",
        listen_port: this.inbound.listen_port,
        exclude_from_sub: this.inbound.exclude_from_sub ?? false,
      }
      this.inbound = createInbound(
        this.inbound.type,
        this.inbound.type != this.inTypes.Tun ? prevConfig : { tag, exclude_from_sub: prevConfig.exclude_from_sub },
      )
      if (this.inbound.type == this.inTypes.Shadowsocks) {
        ;(this.inbound as any).password = RandomUtil.randomSeq(10)
      }
      if (this.inbound.type == this.inTypes.Snell) {
        ;(this.inbound as any).psk = RandomUtil.randomSeq(43)
      }
      if (this.HasInData.includes(this.inbound.type)){
        this.inbound.addrs = []
        this.inbound.out_json = {}
      } else {
        delete this.inbound.addrs
        delete this.inbound.out_json
      }
      this.side = "s"
    },
    add_addr() {
      this.inbound.addrs?.push(<Addr>{ server: location.hostname, server_port: this.inbound.listen_port })
    },
    closeModal() {
      this.updateData(0) // reset
      this.$emit('close')
    },
    async saveChanges() {
      if (!this.$props.visible) return
      if (this.inbound.type == InTypes.HTTP && this.httpIssue) return
      // check duplicate tag
      const isDuplicatedTag = Data().checkTag("inbound", this.inbound.id, this.inbound.tag)
      if (isDuplicatedTag) return
      if (this.inbound.type == InTypes.Mieru) {
        const duplicate = Data().inbounds?.some((item: any) => item.type == InTypes.Mieru && item.id != this.inbound.id)
        if (duplicate) {
          push.error({ message: this.$t('ui.inboundForm.singleMieru') as string })
          return
        }
      }
      if (this.inbound.type == InTypes.Masque) {
        ;(this.inbound as any).version = [3]
        ;(this.inbound as any).system = false
      }

      if (this.inbound.type == InTypes.HTTP) {
        synchronizeHttpInboundClientVersion(this.inbound as any)
      }

      if (this.inbound.type == InTypes.VLESS && this.vlessUsesTransport) {
        this.vlessFlow = ''
      }

      // save data
      this.loading = true
      let clientIds = []
      if (this.hasUser) {
        switch (this.initUsers.model) {
          case 'all':
            clientIds = this.clients.map((c:any) => c.id)
            break
          case 'group':
            clientIds = this.clients.filter((c:any) => this.initUsers.values.includes(c.group)).map((c:any) => c.id)
            break
          case 'client':
            clientIds = this.initUsers.values
        }
      }
      const success = await Data().save("inbounds", this.$props.id == 0 ? "new" : "edit", this.inbound, clientIds)
      if (success) this.closeModal()
      this.loading = false
    },
  },
  computed: {
    vlessUsesTransport() {
      return !!(this.inbound as VLESS).transport?.type
    },
    vlessFlow: {
      get() {
        if (this.vlessUsesTransport) return ''
        return (this.inbound as VLESS).flow ?? ''
      },
      set(value: NonNullable<VLESS['flow']>) {
        ;(this.inbound as VLESS).flow = value
      },
    },
    vlessFlowOptions() {
      return [
        { title: this.$t('none') as string, value: '' },
        { title: 'xtls-rprx-vision', value: 'xtls-rprx-vision' },
      ]
    },
    validate() {
      if (this.inbound == undefined) return false
      if (this.inbound.tag == "") return false
      if (this.inbound.listen_port > 65535 || this.inbound.listen_port < 1) return false
      if (this.OnlyTLS.includes(this.inbound.type) && this.inbound.tls_id == 0) return false
      if (this.inbound.type == InTypes.HTTP && this.httpIssue) return false
      if (this.inbound.type == InTypes.Snell) {
        const snell = this.inbound as any
        if (!['default', 'unshaped', 'unsafe-raw'].includes(snell.mode)) return false
        if (!['shared', 'per-user'].includes(snell.user_mode)) return false
        if (snell.version !== 6) return false
        if (typeof snell.psk !== 'string') return false
        const pskLength = new TextEncoder().encode(snell.psk).length
        if (pskLength > 0 && (pskLength < 12 || pskLength > 255)) return false
      }
      return true
    },
    httpIssue(): string {
      return this.inbound.type === InTypes.HTTP
        ? httpInboundIssue(this.inbound as any, this.$props.tlsConfigs ?? []) ?? ''
        : ''
    },
    clients() {
      return Data().clients?? []
    },
    hasUser() {
      if (this.$props.id > 0) return false
      if (!this.inboundWithUsers.includes(this.inbound.type)) return false
      if (this.inbound.type == InTypes.ShadowTLS && (<ShadowTLS>this.inbound).version < 3 ) return false
      if ((<any>this.inbound).managed) return false
      return true
    },
    externalInbound() {
      return this.inbound.type == InTypes.Mieru || this.inbound.type == InTypes.Masque
    },
  },
  watch: {
    visible(newValue) {
      this.loading = newValue && Number(this.$props.id) > 0
    },
  },
  components: {
    Listen, InTls, HttpInbound, Hysteria2, Naive, Direct, Shadowsocks,
    Users, Hysteria, ShadowTls, TProxy, Multiplex, Tuic, Tun,
    AnyTls, Mieru, Masque, Snell, Transport, AddrVue, OutJsonVue, Dial
  }
}
</script>

<style scoped lang="scss">
.modal-shell {
  background: linear-gradient(180deg, rgba(255, 255, 255, 0.98), rgba(243, 248, 255, 0.96));
  backdrop-filter: blur(24px) saturate(150%);
  border: 1px solid rgba(102, 153, 255, 0.18);
  box-shadow: 0 18px 48px rgba(51, 87, 168, 0.16);
}

.modal-shell__topline {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 10px;
}

.modal-shell__badge {
  letter-spacing: 0.04em;
  font-weight: 700;
}

.modal-shell__badge--soft {
  opacity: 0.88;
}

.modal-shell__title {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  padding-bottom: 14px;
}

.modal-shell__actions {
  padding: 16px 20px 20px;
}

.inbound-advanced { margin-top: 12px; }
.inbound-advanced__hint { margin-top: 3px; color: rgba(var(--v-theme-on-surface), .62); font-size: .75rem; font-weight: 400; }
.subscription-visibility__label { display: flex; flex-direction: column; gap: 3px; white-space: normal; }
.subscription-visibility__label small { color: rgba(var(--v-theme-on-surface), .62); font-size: .75rem; font-weight: 400; }

.modal-shell.v-theme--dark {
  background: linear-gradient(180deg, rgba(18, 23, 37, 0.98), rgba(14, 17, 28, 0.96));
  border-color: rgba(120, 146, 255, 0.16);
  box-shadow: 0 18px 48px rgba(0, 0, 0, 0.36);
}
</style>
