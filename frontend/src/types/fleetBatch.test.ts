import { describe, expect, it } from 'vitest'
import { dispatchFleetBatch, selectFleetBatchTargets } from './fleetBatch'

const targets = [{ id: 'la', name: 'LA' }, { id: 'tk', name: 'TK' }, { id: 'local', name: 'CN2' }]

describe('fleet batch target selection', () => {
  const local = { id: 'local', name: 'CN2', enabled: true, reachable: true }
  const online = { id: 'la', name: 'LA', enabled: true, reachable: true }
  const offline = { id: 'tk', name: 'TK', enabled: true, reachable: false }
  const disabled = { id: 'kr', name: 'KR', enabled: false, reachable: false }

  it('puts local last and ignores disabled servers', () => {
    const selection = selectFleetBatchTargets([local, disabled, online])
    expect(selection.targets.map(server => server.id)).toEqual(['la', 'local'])
    expect(selection.unavailableRemotes).toEqual([])
  })

  it('excludes local when an enabled remote is offline', () => {
    const selection = selectFleetBatchTargets([local, offline, online, disabled])
    expect(selection.targets.map(server => server.id)).toEqual(['la'])
    expect(selection.unavailableRemotes.map(server => server.id)).toEqual(['tk'])
    expect(selection.localTarget).toBeUndefined()
  })

  it('supports a local-only fleet and handles all remotes offline', () => {
    expect(selectFleetBatchTargets([local]).targets).toEqual([local])
    expect(selectFleetBatchTargets([local, offline]).targets).toEqual([])
  })
})

describe('fleet batch command dispatch', () => {
  it('submits remote commands before local without polling completion', async () => {
    const sent: string[] = []
    const result = await dispatchFleetBatch(targets, async target => { sent.push(target.id); return { success: true, msg: '' } }, () => {}, () => {})
    expect(sent).toEqual(['la', 'tk', 'local'])
    expect(result).toEqual({ failedRemoteNames: [], localFailed: false })
  })

  it('continues other remotes but skips local when a remote throws', async () => {
    const sent: string[] = []
    const result = await dispatchFleetBatch(targets, async target => { sent.push(target.id); if (target.id === 'la') throw new Error('offline'); return { success: true, msg: '' } }, () => {}, () => {})
    expect(sent).toEqual(['la', 'tk'])
    expect(result).toEqual({ failedRemoteNames: ['LA (Error: offline)'], localFailed: false })
  })

  it('continues reachable remotes but skips local when another remote is offline', async () => {
    const sent: string[] = []
    const result = await dispatchFleetBatch(targets, async target => { sent.push(target.id); return { success: true, msg: '' } }, () => {}, () => {}, ['KR (offline)'])
    expect(sent).toEqual(['la', 'tk'])
    expect(result).toEqual({ failedRemoteNames: ['KR (offline)'], localFailed: false })
  })

  it('preserves ambiguous response details to prevent an unsafe retry', async () => {
    const result = await dispatchFleetBatch(targets, async target => ({ success: target.id !== 'la', msg: target.id === 'la' ? 'may already have executed; check before retry' : '' }), () => {}, () => {})
    expect(result.failedRemoteNames).toEqual(['LA (may already have executed; check before retry)'])
  })

  it('reports a local failure after remotes succeed', async () => {
    const failed: string[] = []
    const result = await dispatchFleetBatch(targets, async target => ({ success: target.id !== 'local', msg: 'failed' }), () => {}, target => failed.push(target.id))
    expect(failed).toEqual(['local'])
    expect(result).toEqual({ failedRemoteNames: [], localFailed: true })
  })
})
