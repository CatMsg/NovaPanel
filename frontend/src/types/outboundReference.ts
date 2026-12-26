export type OutboundRef = string | { tag: string; peer?: string; exit_node?: string }

export function refTag(value?: OutboundRef | null) {
  return typeof value === 'string' ? value : value?.tag ?? ''
}

export function describeRef(value?: OutboundRef | null) {
  if (!value || typeof value === 'string') return value ?? ''
  const detail = value.peer || value.exit_node
  return detail ? `${value.tag} · ${detail}` : value.tag
}

export function withRefOption(tag: string, key: 'peer' | 'exit_node', value?: string | null): OutboundRef {
  return value?.trim() ? { tag, [key]: value.trim() } : tag
}

export function sameRef(a?: OutboundRef, b?: OutboundRef) {
  const key = (v?: OutboundRef) => typeof v === 'string' ? [v, undefined, undefined] : [v?.tag, v?.peer, v?.exit_node]
  return JSON.stringify(key(a)) === JSON.stringify(key(b))
}
