import { expect, it } from 'vitest'
import { activityHost, classifyActivity, ranking, serviceName } from './networkActivity'

it('matches domain boundaries without guessing from IP addresses or lookalikes', () => {
  expect(serviceName(activityHost({ destination: 'API.GitHub.com.:443' }))).toBe('GitHub')
  expect(serviceName('evilgithub.com')).toBe('')
  expect(serviceName('github.com.example.org')).toBe('')
  expect(serviceName('example.cloudflare.com')).toBe('')
  expect(activityHost({ destination: '[2001:db8::1]:443' })).toBe('2001:db8::1')
})
it('counts both directions once for each connection', () => {
  const row = { id: 'a', serverId: 'local', serverName: 'Local', network: 'tcp', startedAt: '', upload: 12, download: 24 }
  expect(ranking([row, { ...row, id: 'b' }], () => 'GitHub')).toEqual([{ name: 'GitHub', count: 2, bytes: 72 }])
})

it('recognizes service domains at label boundaries and keeps specialised rules first', () => {
  expect(serviceName('CLIENTS1.Google.com.')).toBe('Google')
  expect(serviceName('www.gstatic.com')).toBe('Google')
  expect(serviceName('m.hotmail.com')).toBe('Outlook')
  expect(serviceName('imap.gmail.com')).toBe('Gmail')
  expect(serviceName('play.googleapis.com')).toBe('Google Play')
  expect(serviceName('registry.npmjs.org')).toBe('npm')
  expect(serviceName('log.tailscale.com')).toBe('Tailscale')
  expect(serviceName('google.com.example.org')).toBe('')
  expect(serviceName('fakegoogle.com')).toBe('')
})

it('labels observed protocols and connectivity checks without guessing an app from a shared IP or TLS', () => {
  const ip = { destination: '192.0.2.1:9527' }
  expect(classifyActivity({ ...ip, protocol: 'ssh' })).toEqual({kind:'protocol', name:'SSH'})
  expect(classifyActivity({ ...ip, protocol: 'TLS' }).kind).toBe('unknown')
  expect(classifyActivity(ip).kind).toBe('unknown')
  expect(classifyActivity({ ...ip, method: 'GET', target: '/generate_204' }).kind).toBe('probe')
  expect(classifyActivity({ ...ip, method: 'GET', target: '/generate_204extra' }).kind).toBe('unknown')
  expect(classifyActivity({ domain: 'cloudflare-ech.com' }).name).toBe('Cloudflare ECH')
})
