import { describe, expect, it } from 'vitest'
import { createInbound, type Masque, type Snell } from './inbounds'

describe('inbound subscription visibility', () => {
  it('defaults new inbounds to visible', () => {
    expect(createInbound('socks').exclude_from_sub).toBe(false)
  })

  it('preserves an explicit hide setting', () => {
    expect(createInbound('socks', { exclude_from_sub: true }).exclude_from_sub).toBe(true)
  })

  it('defaults new VLESS inbounds to no flow and preserves selected Vision', () => {
    expect((createInbound('vless') as any).flow).toBe('')
    expect((createInbound('vless', { flow: 'xtls-rprx-vision' } as any) as any).flow).toBe('xtls-rprx-vision')
  })

  it('defaults new Naive subscriptions to HTTP/2', () => {
    expect((createInbound('naive') as any).http_version).toBe('http2')
    expect((createInbound('naive', { http_version: 'http3' } as any) as any).http_version).toBe('http3')
  })

  it('defaults new MASQUE inbounds to sing-box and Mihomo compatibility', () => {
    expect((createInbound('masque') as Masque).mihomo_compatible).toBe(true)
  })

  it('preserves an explicit native-only MASQUE setting', () => {
    expect((createInbound('masque', { mihomo_compatible: false }) as Masque).mihomo_compatible).toBe(false)
  })

  it('defaults Snell to managed v6 without TLS', () => {
    const inbound = createInbound('snell') as Snell
    expect(inbound.version).toBe(6)
    expect(inbound.mode).toBe('default')
    expect(inbound.user_mode).toBe('per-user')
    expect(inbound.tls_id).toBe(0)
  })

  it('preserves an explicit per-user Snell authentication mode', () => {
    expect((createInbound('snell', { user_mode: 'per-user' }) as Snell).user_mode).toBe('per-user')
  })

  it('preserves a selected Snell v6 mode', () => {
    for (const mode of ['default', 'unshaped', 'unsafe-raw'] as const) {
      expect((createInbound('snell', { mode }) as Snell).mode).toBe(mode)
    }
  })
})
