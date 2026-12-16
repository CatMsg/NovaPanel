import { describe, expect, it } from 'vitest'
import { changedSettings } from './settingChanges'

describe('changedSettings', () => {
  it('submits only edited values so stale budget fields are left untouched', () => {
    const previous = {
      subUpdates: '12',
      trafficBudgetOffsetBytes: '0',
      trafficBudgetAccountingUncertain: 'true',
      subMode: 'slave',
      subDomain: '',
      subCertFile: '',
      subKeyFile: '',
    }
    const current = { ...previous, subUpdates: '24' }

    expect(changedSettings(current, previous)).toEqual({ subUpdates: '24' })
  })

  it('includes companion subscription certificate settings when the mode changes', () => {
    const previous = {
      subMode: 'slave',
      subDomain: 'edge.example',
      subCertFile: '/old/cert',
      subKeyFile: '/old/key',
      subUpdates: '12',
    }
    const current = { ...previous, subMode: 'master' }

    expect(changedSettings(current, previous)).toEqual({
      subMode: 'master',
      subDomain: 'edge.example',
      subCertFile: '/old/cert',
      subKeyFile: '/old/key',
    })
  })
})
