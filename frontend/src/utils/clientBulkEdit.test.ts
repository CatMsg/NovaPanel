import { describe, expect, it } from 'vitest'
import type { Client } from '@/types/clients'
import { newBulkClientEdit, prepareBulkClientEdits } from './clientBulkEdit'

function suspendedClient(): Client {
  return {
    id: 1, name: 'suspended', enable: false, inbounds: [1, 10],
    volume: 1024 ** 3, expiry: 1_900_000_000,
    up: 4, down: 6, uploadLimit: 0, downloadLimit: 0, desc: '', group: '',
  }
}

describe('bulk client editor', () => {
  it('keeps suspensions by default and can retry a failed change without applying it twice', () => {
    const client = suspendedClient()
    const edit = { ...newBulkClientEdit(), addVolume: 2, addDays: 1, uploadLimit: 1 }
    const first = prepareBulkClientEdits([client], 'change_limits', edit)
    expect(first[0]).toMatchObject({
      enable: false, enableIfEligible: false,
      volume: 3 * 1024 ** 3, expiry: 1_900_086_400, uploadLimit: 125_000,
    })
    expect(prepareBulkClientEdits([client], 'change_limits', edit)).toEqual(first)
    expect(client).toEqual(suspendedClient())
  })

  it('only requests reactivation for an explicit limit change, never an inbound edit', () => {
    const client = suspendedClient()
    const edit = { ...newBulkClientEdit(), enableIfEligible: true, inboundTags: [2, 10] }
    expect(prepareBulkClientEdits([client], 'change_limits', edit)[0].enableIfEligible).toBe(true)
    const add = prepareBulkClientEdits([client], 'add_inbounds', edit)
    const remove = prepareBulkClientEdits([client], 'remove_inbounds', edit)
    expect(add[0]).toMatchObject({ enableIfEligible: false, inbounds: [1, 2, 10] })
    expect(remove[0]).toMatchObject({ enableIfEligible: false, inbounds: [1] })
    expect(client).toEqual(suspendedClient())
  })
})
