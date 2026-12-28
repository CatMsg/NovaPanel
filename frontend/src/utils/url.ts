export function appendUrlPathSegment(baseUrl: string, segment: string): string {
  const value = baseUrl.trim()
  const normalizedSegment = segment.replace(/^\/+|\/+$/g, '')
  if (!value || !normalizedSegment) return ''

  const suffixIndex = value.search(/[?#]/)
  const base = suffixIndex < 0 ? value : value.slice(0, suffixIndex)
  const suffix = suffixIndex < 0 ? '' : value.slice(suffixIndex)
  const rooted = base.startsWith('/')
  const trimmedBase = base.replace(/\/+$/, '')
  const pathBase = trimmedBase || (rooted ? '' : base)
  return `${pathBase}/${normalizedSegment}${suffix}`
}

export function clientSubscriptionURL(base: string | undefined, name: string | undefined, format: string): string {
  if (!base || !name) return ''
  const url = appendUrlPathSegment(base, encodeURIComponent(name))
  if (!url) return ''
  const [head, fragment = ''] = url.split(/(#.*)/, 2)
  const [path, query = ''] = head.split(/\?(.*)/, 2)
  // Preserve the original encoding of unrelated gateway parameters.
  const parts = query.split('&').filter(part => part && !new URLSearchParams(part).has('format'))
  if (format !== 'auto') parts.push('format=' + encodeURIComponent(format))
  return path + (parts.length ? '?' + parts.join('&') : '') + fragment
}
