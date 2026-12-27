import { expect, it } from 'vitest'
import { activityHost, ranking, serviceName } from './networkActivity'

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
