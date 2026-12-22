// A stopped run must never schedule another tick, even after a quick restart.
export function createPoller(task: (current: () => boolean) => Promise<void>, interval: number) {
  let generation = 0
  let active = false
  let timer: ReturnType<typeof setTimeout> | undefined

  async function tick(run: number) {
    const current = () => active && generation === run
    try {
      await task(current)
    } finally {
      if (current()) timer = setTimeout(() => void tick(run), interval)
    }
  }

  return {
    start() {
      if (active) return
      active = true
      void tick(++generation)
    },
    stop() {
      active = false
      clearTimeout(timer)
    },
  }
}
