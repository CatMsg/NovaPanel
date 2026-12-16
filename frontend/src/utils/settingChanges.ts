const subscriptionTLSSettings = ['subMode', 'subDomain', 'subCertFile', 'subKeyFile'] as const

export function changedSettings(
  current: Record<string, string>,
  previous: Record<string, string>,
): Record<string, string> {
  const changes: Record<string, string> = {}
  for (const [key, value] of Object.entries(current)) {
    if (previous[key] !== value) changes[key] = value
  }

  // Automatic subscription-certificate selection needs the current companion
  // values when the mode or domain changes, even if those values are unchanged.
  if (subscriptionTLSSettings.some((key) => Object.hasOwn(changes, key))) {
    for (const key of subscriptionTLSSettings) {
      if (Object.hasOwn(current, key)) changes[key] = current[key]
    }
  }
  return changes
}
