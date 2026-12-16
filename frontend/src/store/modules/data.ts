import HttpUtils from '@/plugins/httputil'
import { defineStore } from 'pinia'
import { push } from 'notivue'
import { i18n } from '@/locales'
import { Inbound } from '@/types/inbounds'
import { Client } from '@/types/clients'
import { Config } from '@/types/config'
import { Outbound } from '@/types/outbounds'
import { Endpoint } from '@/types/endpoints'
import { Srv } from '@/types/services'
import { tls } from '@/types/tls'

export interface OnlineState {
  inbound: string[]
  outbound: string[]
  user: string[]
}

interface LoadDataPayload {
  onlines?: OnlineState
  lastLog?: string
  config?: Config
  clients?: Client[]
  tls?: tls[]
  inbounds?: Inbound[]
  outbounds?: Outbound[]
  endpoints?: Endpoint[]
  services?: Srv[]
  subURI?: string
  subMode?: string
  subAggregateURI?: string
  enableTraffic?: boolean
  lastUpdate?: number
}

export const defaultReloadItems = [
  'g-cpu',
  'g-mem',
  'g-dsk',
  'g-swp',
  'h-cpu',
  'h-mem',
  'h-net',
  'hp-net',
  'h-dio',
  'i-sys',
  'i-sbd',
]
export const reloadItemsStorageKey = 'reloadItems:v2'

const parseReloadItems = (value: string | null) => {
  if (!value) return []
  return value.split(',').map((item) => item.trim()).filter(Boolean)
}

const normalizeReloadItems = (items: string[]) => Array.from(new Set([
  ...defaultReloadItems,
  ...items,
]))

interface LoadLifecycle {
  requestVersion: number
  fullLoadRequired: boolean
}

const loadLifecycles = new WeakMap<object, LoadLifecycle>()
const clientUsageRequestVersions = new WeakMap<object, number>()

const getLoadLifecycle = (store: object): LoadLifecycle => {
  let lifecycle = loadLifecycles.get(store)
  if (!lifecycle) {
    lifecycle = { requestVersion: 0, fullLoadRequired: false }
    loadLifecycles.set(store, lifecycle)
  }
  return lifecycle
}

const storedReloadItems = parseReloadItems(
  localStorage.getItem(reloadItemsStorageKey)
)
const initialReloadItems = normalizeReloadItems(storedReloadItems)

localStorage.setItem(reloadItemsStorageKey, initialReloadItems.join(','))

const Data = defineStore('Data', {
  state: () => ({
    lastLoad: 0,
    reloadItems: initialReloadItems,
    subURI: "",
    subMode: "slave",
    subAggregateURI: "",
    enableTraffic: false,
    onlines: {inbound: <string[]>[], outbound: <string[]>[], user: <string[]>[]} as OnlineState,
    config: {} as Config,
    inbounds: [] as Inbound[],
    outbounds: [] as Outbound[],
    services: [] as Srv[],
    endpoints: [] as Endpoint[],
    clients: [] as Client[],
    tlsConfigs: [] as tls[],
  }),
  actions: {
    async loadData() {
      const lifecycle = getLoadLifecycle(this)
      const requestVersion = ++lifecycle.requestVersion
      const options = this.lastLoad > 0 && !lifecycle.fullLoadRequired ? {lu: this.lastLoad} : {}
      const msg = await HttpUtils.get('api/load', options)
      if (requestVersion !== lifecycle.requestVersion) return
      if(msg.success) {
        const payload = msg.obj
        if (!payload || typeof payload !== 'object' || Array.isArray(payload)) return
        if (payload.onlines) this.onlines = payload.onlines
        if (payload.lastLog) {
          push.error({
            title: i18n.global.t('error.core'),
            duration: 5000,
            message: payload.lastLog
          })
        }

        if (payload.config) {
          this.setNewData(payload, true)
        }
      }
    },
    async refreshClientUsage() {
      const lifecycle = getLoadLifecycle(this)
      const loadVersion = lifecycle.requestVersion
      const requestVersion = (clientUsageRequestVersions.get(this) ?? 0) + 1
      clientUsageRequestVersions.set(this, requestVersion)
      const msg = await HttpUtils.get('api/client-usage')
      if (!msg.success || !Array.isArray(msg.obj)) return
      if (clientUsageRequestVersions.get(this) !== requestVersion || lifecycle.requestVersion !== loadVersion) return

      const usageById = new Map<number, { up: number; down: number }>()
      for (const row of msg.obj) {
        if (!row || !Number.isSafeInteger(row.id) || typeof row.up !== 'number' || typeof row.down !== 'number') continue
        if (!Number.isFinite(row.up) || !Number.isFinite(row.down)) continue
        usageById.set(row.id, { up: row.up, down: row.down })
      }
      this.clients = this.clients.map((client) => {
        const usage = client.id == null ? undefined : usageById.get(client.id)
        return usage ? { ...client, up: usage.up, down: usage.down } : client
      })
    },
    setNewData(data: LoadDataPayload, isFullLoad = false) {
      const lifecycle = getLoadLifecycle(this)
      lifecycle.requestVersion++
      if (isFullLoad) {
        if (typeof data.lastUpdate === 'number' && Number.isFinite(data.lastUpdate)) {
          // The request generation rejects stale reads; server versions may reset across process restarts.
          this.lastLoad = data.lastUpdate
          lifecycle.fullLoadRequired = false
        } else {
          lifecycle.fullLoadRequired = true
        }
      } else {
        lifecycle.fullLoadRequired = true
      }
      if (Object.hasOwn(data, 'subURI')) this.subURI = data.subURI ?? ''
      if (data.subMode) this.subMode = data.subMode
      if (Object.hasOwn(data, 'subAggregateURI')) this.subAggregateURI = data.subAggregateURI ?? ''
      else if (data.subMode == 'slave') this.subAggregateURI = ''
      if (Object.hasOwn(data, 'enableTraffic')) this.enableTraffic = data.enableTraffic ?? false
      if (data.config) this.config = data.config
      if (data.onlines) this.onlines = data.onlines
      if (Object.hasOwn(data, 'clients')) this.clients = data.clients ?? []
      if (Object.hasOwn(data, 'inbounds')) this.inbounds = data.inbounds ?? []
      if (Object.hasOwn(data, 'outbounds')) this.outbounds = data.outbounds ?? []
      if (Object.hasOwn(data, 'services')) this.services = data.services ?? []
      if (Object.hasOwn(data, 'endpoints')) this.endpoints = data.endpoints ?? []
      if (Object.hasOwn(data, 'tls')) this.tlsConfigs = data.tls ?? []
    },
    async loadInbounds(ids: number[]): Promise<Inbound[]> {
      const options = ids.length > 0 ? {id: ids.join(",")} : {}
      const msg = await HttpUtils.get('api/inbounds', options)
      if(msg.success) {
        return msg.obj.inbounds
      }
      return <Inbound[]>[]
    },
    async loadClients(id: number): Promise<Client> {
      const options = id > 0 ? {id: id} : {}
      const msg = await HttpUtils.get('api/clients', options)
      if (!msg.success) throw new Error(msg.msg || 'Failed to load client')
      const clients = Array.isArray(msg.obj?.clients) ? msg.obj.clients : []
      const client = clients.find((item: Client) => Number(item.id) === id)
      if (!client) {
        push.error({
          title: i18n.global.t('failed'),
          message: i18n.global.t('error.invalidData'),
        })
        throw new Error(`Client ${id} was not returned by the API`)
      }
      return client
    },
    async preflightSave (object: string, action: string, data: any, initUsers?: number[]): Promise<any | null> {
      const postData = {
        object: object,
        action: action,
        data: JSON.stringify(data, null, 2),
        initUsers: initUsers?.join(',') ?? undefined
      }
      const preflight = await HttpUtils.post('api/preflight', postData)
      if (!preflight.success) return null
      if (preflight.obj?.changed === false) {
        push.info({ message: i18n.global.t('noChanges') })
      }
      if (Array.isArray(preflight.obj?.warnings) && preflight.obj.warnings.length > 0) {
        push.warning({ message: preflight.obj.warnings.join('\n') })
      }
      return preflight.obj
    },
    async save (object: string, action: string, data: any, initUsers?: number[]): Promise<boolean> {
      const postData = {
        object: object,
        action: action,
        data: JSON.stringify(data, null, 2),
        initUsers: initUsers?.join(',') ?? undefined
      }
      const preflight = await this.preflightSave(object, action, data, initUsers)
      if (!preflight) return false
      if (preflight.changed === false) return true
      const msg = await HttpUtils.post('api/save', postData)
      if (msg.success) {
        const objectName = ['tls', 'config'].includes(object) ? object : object.substring(0, object.length - 1)
        push.success({
          title: i18n.global.t('success'),
          duration: 5000,
          message: i18n.global.t('actions.' + action) + " " + i18n.global.t('objects.' + objectName)
        })
        this.setNewData(msg.obj)
      }
      return msg.success
    },
    // Check duplicate client name
    checkClientName (id: number, newName: string): boolean {
      const oldName = id > 0 ? this.clients.findLast((i: any) => i.id == id)?.name : null
      if (newName != oldName && this.clients.findIndex((c: any) => c.name == newName) != -1) {
        push.error({
          message: i18n.global.t('error.dplData') + ": " + i18n.global.t('client.name')
        })
        return true
      }
      return false
    },
    // Check bulk client names
    checkBulkClientNames (names: string[]): boolean {
      const newNames = new Set(names)
      const oldNames = new Set(this.clients.map((c: any) => c.name))
      const allNames = new Set([...oldNames, ...newNames])
      if (newNames.size != names.length || oldNames.size + newNames.size != allNames.size) {
        push.error({
          message: i18n.global.t('error.dplData') + ": " + i18n.global.t('client.name')
        })
        return true
      }
      return false
    },
    // check duplicate tag
    checkTag (object: string, id: number, tag: string): boolean {
      let objects = <any[]>[]
      switch (object) {
        case 'inbound':
          objects = this.inbounds
          break
        case 'outbound':
          objects = this.outbounds
          break
        case 'service':
          objects = this.services
          break
        case 'endpoint':
          objects = this.endpoints
          break
        default:
          return false
      }
      const oldObject = id > 0 ? objects.findLast((i: any) => i.id == id) : null
      if (tag != oldObject?.tag && objects.findIndex((i: any) => i.tag == tag) != -1) {
        push.error({
          message: i18n.global.t('error.dplData') + ": " + i18n.global.t('objects.tag')
        })
        return true
      }
      return false
    },
  }
})

export default Data
