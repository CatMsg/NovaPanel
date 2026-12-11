export type NaiveHTTPVersion = 'http2' | 'http3'

export interface NaiveVersionSettings {
  network?: string
  http_version?: string
  out_json?: { quic?: boolean } | null
  quic_congestion_control?: string
}

export function effectiveNaiveVersion(data: NaiveVersionSettings): NaiveHTTPVersion {
  if (data.network === 'tcp') return 'http2'
  if (data.network === 'udp') return 'http3'
  if (data.http_version === 'http2' || data.http_version === 'http3') return data.http_version
  if (typeof data.out_json?.quic === 'boolean') return data.out_json.quic ? 'http3' : 'http2'
  return data.quic_congestion_control ? 'http3' : 'http2'
}
