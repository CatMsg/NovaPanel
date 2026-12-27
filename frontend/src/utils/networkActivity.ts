export interface ActivityRow {
  id: string; serverId: string; serverName: string; user?: string; sourceIp?: string
  startedAt: string; endedAt?: string; domain?: string; destination?: string; network: string
  protocol?: string; inbound?: string; outbound?: string; upload: number; download: number
  method?: string; target?: string; status?: number; media?: string
}

const services: Record<string, string> = {
  'google.com': 'Google', 'gstatic.com': 'Google', 'googleapis.com': 'Google',
  'googleusercontent.com': 'Google', 'googleadservices.com': 'Google Ads',
  'gmail.com': 'Gmail', 'mail.google.com': 'Gmail', 'googlemail.com': 'Gmail',
  'play.google.com': 'Google Play', 'play.googleapis.com': 'Google Play',
  'safebrowsing.googleapis.com': 'Google Safe Browsing', 'dns.google': 'Google Public DNS',
  'mtalk.google.com': 'Google Push', 'android.com': 'Android', 'youtube-nocookie.com': 'YouTube',
  'hotmail.com': 'Outlook', 'outlook.com': 'Outlook', 'outlook.office365.com': 'Outlook',
  'microsoftonline.com': 'Microsoft Entra', 'microsoft.com': 'Microsoft', 'office.com': 'Microsoft 365',
  'office365.com': 'Microsoft 365', 'onedrive.com': 'OneDrive', 'bing.com': 'Bing',
  'cloudflare-dns.com': 'Cloudflare DNS', 'cloudflare-ech.com': 'Cloudflare ECH',
  'nel.cloudflare.com': 'Cloudflare NEL', 'one.one.one.one': 'Cloudflare DNS',
  'tailscale.com': 'Tailscale', 'tailscale.io': 'Tailscale', 'mapbox.com': 'Mapbox',
  'grafana.com': 'Grafana', 'revenuecat.com': 'RevenueCat', 'golang.org': 'Go',
  'npmjs.org': 'npm', 'npmjs.com': 'npm', 'pypi.org': 'PyPI', 'pythonhosted.org': 'PyPI',
  'docker.io': 'Docker', 'docker.com': 'Docker', 'ghcr.io': 'GitHub', 'gitlab.com': 'GitLab',
  'apple.com': 'Apple', 'apple-dns.net': 'Apple', 'aaplimg.com': 'Apple', 'mzstatic.com': 'Apple',
  'icloud-content.com': 'iCloud', 'amemv.com': 'Douyin', 'douyinpic.com': 'Douyin',
  'douyinvod.com': 'Douyin', 'wechat.com': 'WeChat', 'weixin.qq.com': 'WeChat',
  'steamstatic.com': 'Steam', 'steamcommunity.com': 'Steam', 'facebook.com': 'Facebook',
  'fbcdn.net': 'Facebook', 'reddit.com': 'Reddit',
  'redd.it': 'Reddit', 'oculus.com': 'Meta', 'anthropic.com': 'Anthropic',
  'googlevideo.com': 'YouTube', 'youtube.com': 'YouTube', 'ytimg.com': 'YouTube',
  'telegram.org': 'Telegram', 't.me': 'Telegram', 'telegram.me': 'Telegram',
  'chatgpt.com': 'ChatGPT', 'openai.com': 'OpenAI', 'claude.ai': 'Claude',
  'github.com': 'GitHub', 'githubusercontent.com': 'GitHub', 'githubassets.com': 'GitHub',
  'netflix.com': 'Netflix', 'nflxvideo.net': 'Netflix', 'nflximg.net': 'Netflix',
  'instagram.com': 'Instagram', 'cdninstagram.com': 'Instagram',
  'tiktok.com': 'TikTok', 'tiktokcdn.com': 'TikTok', 'douyin.com': 'Douyin',
  'discord.com': 'Discord', 'discord.gg': 'Discord', 'discordapp.net': 'Discord',
  'icloud.com': 'iCloud', 'spotify.com': 'Spotify', 'scdn.co': 'Spotify',
  'x.com': 'X', 'twitter.com': 'X', 'twimg.com': 'X', 'whatsapp.net': 'WhatsApp',
  'bilibili.com': 'Bilibili', 'bilivideo.com': 'Bilibili', 'steampowered.com': 'Steam',
}

export function activityHost(row: Pick<ActivityRow, 'domain' | 'destination'>) {
  const target = row.destination || ''
  const host = target.startsWith('[') ? target.slice(1).split(']')[0] : target.split(':').length === 2 ? target.split(':')[0] : target
  return (row.domain || host).toLowerCase().replace(/\.$/, '')
}

export function serviceName(host: string) {
  let suffix = host.toLowerCase().replace(/\.$/, '')
  while (suffix.includes('.')) {
    if (Object.hasOwn(services, suffix)) return services[suffix]
    suffix = suffix.slice(suffix.indexOf('.') + 1)
  }
  return ''
}

// Use an observed application protocol only when a service cannot be named.
// A port, IP address or generic TLS/QUIC transport is not an app identity.
const protocols = new Set(['ssh', 'stun', 'bittorrent', 'dns', 'ntp', 'rdp', 'smtp', 'imap', 'ftp', 'rtsp'])
export function classifyActivity(row: Pick<ActivityRow, 'domain' | 'destination' | 'protocol' | 'target' | 'method'>) {
  const host = activityHost(row)
  if ((row.method === 'GET' && row.target?.split('?')[0] === '/generate_204') ||
      host === 'connectivitycheck.android.com' || host === 'connectivitycheck.gstatic.com') {
    return { kind: 'probe', name: '' } as const
  }
  const name = serviceName(host)
  if (name) return { kind: 'service', name } as const
  const proto = row.protocol?.toLowerCase() || ''
  if (protocols.has(proto)) return { kind: 'protocol', name: proto === 'bittorrent' ? 'BitTorrent' : proto.toUpperCase() } as const
  return { kind: 'unknown', name: '' } as const
}

export function ranking<T extends ActivityRow>(rows: T[], key: (row: T) => string) {
  const totals = new Map<string, { name: string; bytes: number; count: number }>()
  for (const row of rows) {
    const name = key(row)
    const item = totals.get(name) ?? { name, bytes: 0, count: 0 }
    item.count++
    item.bytes += row.upload + row.download
    totals.set(name, item)
  }
  return [...totals.values()].sort((a, b) => b.bytes - a.bytes || b.count - a.count).slice(0, 5)
}
