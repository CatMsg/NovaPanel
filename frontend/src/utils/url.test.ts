import { describe, expect, it } from 'vitest'
import { appendUrlPathSegment, clientSubscriptionURL } from './url'

describe('appendUrlPathSegment', () => {
  it.each([
    ['trailing slash', 'https://panel.example/sub/', 'https://panel.example/sub/aggregate'],
    ['no trailing slash', 'https://panel.example/sub', 'https://panel.example/sub/aggregate'],
    ['query', 'https://panel.example/sub?key=value', 'https://panel.example/sub/aggregate?key=value'],
    ['fragment', 'https://panel.example/sub#settings', 'https://panel.example/sub/aggregate#settings'],
    ['root path', '/', '/aggregate'],
    ['blank base', '  ', ''],
  ])('%s', (_name, base, expected) => {
    expect(appendUrlPathSegment(base, 'aggregate')).toBe(expected)
  })
})

describe('clientSubscriptionURL', () => {
  it('keeps query and fragment and encodes the account once', () => {
    expect(clientSubscriptionURL('https://host/sub?key=a%2Bb~&format=raw#x#y', 'a#b ?', 'clash'))
      .toBe('https://host/sub/a%23b%20%3F?key=a%2Bb~&format=clash#x#y')
  })
  it('does not force a format in auto mode', () => {
    expect(clientSubscriptionURL('/sub/?format=json&key=abc', 'alice', 'auto')).toBe('/sub/alice?key=abc')
    expect(clientSubscriptionURL('/sub/', 'alice', 'json')).toBe('/sub/alice?format=json')
    expect(clientSubscriptionURL(undefined, 'alice', 'raw')).toBe('')
  })
})
