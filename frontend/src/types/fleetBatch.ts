export interface FleetBatchTarget { id: string; name: string }
export interface FleetBatchResponse { success: boolean; msg: string }

export function selectFleetBatchTargets<T extends FleetBatchTarget & { enabled: boolean; reachable: boolean }>(servers: T[]): {
  targets: T[]; unavailableRemotes: T[]; localTarget?: T
} {
  const remoteServers = servers.filter(server => server.id !== 'local' && server.enabled)
  const unavailableRemotes = remoteServers.filter(server => !server.reachable)
  const localTarget = unavailableRemotes.length ? undefined : servers.find(server => server.id === 'local' && server.reachable)
  return {
    targets: [...remoteServers.filter(server => server.reachable), ...(localTarget ? [localTarget] : [])],
    unavailableRemotes,
    localTarget,
  }
}

export async function dispatchFleetBatch<T extends FleetBatchTarget>(
  targets: T[],
  send: (target: T) => Promise<FleetBatchResponse>,
  progress: (target: T, index: number) => void,
  failed: (target: T, message: string) => void,
  unavailableRemoteNames: string[] = [],
): Promise<{ failedRemoteNames: string[]; localFailed: boolean }> {
  const failedRemoteNames = [...unavailableRemoteNames]
  let localFailed = false
  for (let index = 0; index < targets.length; index += 1) {
    const target = targets[index]
    if (target.id === 'local' && failedRemoteNames.length > 0) break
    progress(target, index)
    let response: FleetBatchResponse
    try {
      response = await send(target)
    } catch (error) {
      response = { success: false, msg: String(error) }
    }
    if (!response.success) {
      if (target.id === 'local') localFailed = true
      else failedRemoteNames.push(response.msg ? `${target.name} (${response.msg})` : target.name)
      failed(target, response.msg)
      if (target.id === 'local') break
    }
  }
  return { failedRemoteNames, localFailed }
}
