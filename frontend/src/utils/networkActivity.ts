export interface ActivityRow {
  id: string; serverId: string; serverName: string; user?: string; sourceIp?: string
  startedAt: string; endedAt?: string; domain?: string; destination?: string; network: string
  protocol?: string; inbound?: string; outbound?: string; upload: number; download: number
  method?: string; target?: string; status?: number; media?: string
}

const services: Record<string, string> = {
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
  let suffix = host
  while (suffix.includes('.')) {
    if (Object.hasOwn(services, suffix)) return services[suffix]
    suffix = suffix.slice(suffix.indexOf('.') + 1)
  }
  return ''
}

export function ranking(rows: ActivityRow[], key: (row: ActivityRow) => string) {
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
