import type { Client } from '@/types/clients'

export function newBulkClientEdit() {
  return {
    enableIfEligible: false,
    addDays: 0,
    addVolume: 0,
    uploadLimit: null as number | null,
    downloadLimit: null as number | null,
    inboundTags: [] as number[],
  }
}

export function prepareBulkClientEdits(
  clients: Client[],
  mode: string,
  edit: ReturnType<typeof newBulkClientEdit>,
) {
  return clients.map(client => {
    // Both preflight and save can fail. Never apply a draft to the store.
    const next = {
      ...client,
      inbounds: [...client.inbounds],
      enableIfEligible: mode === 'change_limits' && edit.enableIfEligible,
    }
    if (mode === 'change_limits') {
      if (edit.addVolume && next.volume > 0) next.volume += Math.round(edit.addVolume * 1024 ** 3)
      if (edit.addDays && next.expiry > 0) next.expiry += Math.round(edit.addDays * 86400)
      if (edit.uploadLimit !== null && Number.isFinite(edit.uploadLimit))
        next.uploadLimit = Math.round(Math.max(0, edit.uploadLimit) * 1_000_000 / 8)
      if (edit.downloadLimit !== null && Number.isFinite(edit.downloadLimit))
        next.downloadLimit = Math.round(Math.max(0, edit.downloadLimit) * 1_000_000 / 8)
    } else if (mode === 'add_inbounds') {
      next.inbounds = [...new Set([...next.inbounds, ...edit.inboundTags])].sort((a, b) => a - b)
    } else if (mode === 'remove_inbounds') {
      next.inbounds = next.inbounds.filter(id => !edit.inboundTags.includes(id))
    }
    return next
  })
}
