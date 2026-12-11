import { describe, expect, it } from 'vitest'
import { effectiveNaiveVersion } from './naiveVersion'

describe('Naive subscription version', () => {
  it('respects the available inbound listener first', () => {
    expect(effectiveNaiveVersion({ network: 'tcp', http_version: 'http3' })).toBe('http2')
    expect(effectiveNaiveVersion({ network: 'udp', http_version: 'http2' })).toBe('http3')
  })

  it('lets explicit selection override previous outbound settings', () => {
    expect(effectiveNaiveVersion({ http_version: 'http2', out_json: { quic: true }, quic_congestion_control: 'bbr' })).toBe('http2')
    expect(effectiveNaiveVersion({ http_version: 'http3', out_json: { quic: false } })).toBe('http3')
  })

  it('preserves legacy outbound choice and defaults when unset', () => {
    expect(effectiveNaiveVersion({ out_json: { quic: true } })).toBe('http3')
    expect(effectiveNaiveVersion({ out_json: { quic: false }, quic_congestion_control: 'bbr' })).toBe('http2')
    expect(effectiveNaiveVersion({ quic_congestion_control: 'bbr' })).toBe('http3')
    expect(effectiveNaiveVersion({})).toBe('http2')
  })
})
