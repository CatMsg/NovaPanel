import { expect, it } from 'vitest'
import { describeRef, refTag, sameRef, withRefOption } from './outboundReference'

it('keeps ordinary tags compatible when clearing an option', () => {
  expect(sameRef('wg', { tag: 'wg' })).toBe(true)
  expect(withRefOption('wg', 'peer', ' ')).toBe('wg')
  expect(refTag(null)).toBe('')
})

it('distinguishes group members by provider, peer and exit node', () => {
  const peer = withRefOption('wg', 'peer', ' a ')
  expect(describeRef(peer)).toBe('wg · a')
  expect(refTag(peer)).toBe('wg')
  expect(sameRef(peer, { tag: 'wg', peer: 'b' })).toBe(false)
  expect(sameRef(peer, { tag: 'other', peer: 'a' })).toBe(false)
  expect(sameRef(peer, withRefOption('wg', 'exit_node', 'a'))).toBe(false)
})
