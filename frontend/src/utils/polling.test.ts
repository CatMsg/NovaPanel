import { afterEach, expect, it, vi } from 'vitest'
import { createPoller } from './polling'

afterEach(() => { vi.useRealTimers() })

it('does not overlap slow calls or restart after unmount', async () => {
  vi.useFakeTimers()
  let finish!: () => void
  const task = vi.fn(() => new Promise<void>(resolve => { finish = resolve }))
  const poll = createPoller(task, 2000)
  poll.start()
  poll.start()
  await vi.advanceTimersByTimeAsync(10000)
  expect(task).toHaveBeenCalledTimes(1)
  poll.stop()
  finish()
  await vi.advanceTimersByTimeAsync(10000)
  expect(task).toHaveBeenCalledTimes(1)
  expect(vi.getTimerCount()).toBe(0)
})

it('ignores late responses after hiding and reopening the page', async () => {
  vi.useFakeTimers()
  let finish!: () => void
  const results: number[] = []
  let calls = 0
  const poll = createPoller(async current => {
    const id = ++calls
    if (id === 1) await new Promise<void>(resolve => { finish = resolve })
    if (current()) results.push(id)
  }, 2000)
  poll.start()
  poll.stop()
  poll.start()
  finish()
  await vi.advanceTimersByTimeAsync(4000)
  expect(results).toEqual([2, 3, 4])
  poll.stop()
  expect(vi.getTimerCount()).toBe(0)
})
