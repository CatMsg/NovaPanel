import { expect, test } from '@playwright/test'
import { installBaseMocks, json } from './mockApi'

const settings = {
  webListen: '', webDomain: '', webPort: '2095', webCertFile: '', webKeyFile: '', webPath: '/app/', webURI: '',
  sessionMaxAge: '0', loginTrustedProxies: '', loginBanAllowlist: '',
  trafficBudgetEnabled: 'false', trafficBudgetLimitBytes: '0', trafficBudgetReserveBytes: '0', trafficBudgetOffsetBytes: '0',
  trafficBudgetAccountingMode: 'tx', trafficBudgetInterface: 'auto', trafficBudgetCycleDay: '1', trafficBudgetCycleHour: '0',
  trafficBudgetWarningPercent: '80', trafficBudgetCriticalPercent: '90', timeLocation: 'Asia/Shanghai',
  subListen: '', subPort: '2096', subPath: '/sub/', subDomain: '', subCertFile: '', subKeyFile: '', subUpdates: '12',
  subEncode: 'true', subShowInfo: 'true', subURI: '', subMode: 'slave', subMasterSources: '', subJsonExt: '', subClashExt: '',
}

test('settings can be edited and saved after preflight', async ({ page }) => {
  await installBaseMocks(page, true)
  let saveCalled = false
  await page.route('**/api/settings**', route => route.fulfill({ status: 200, contentType: 'application/json', body: json(settings) }))
  await page.route('**/api/preflight**', route => route.fulfill({ status: 200, contentType: 'application/json', body: json({ changed: true, warnings: [] }) }))
  await page.route('**/api/save**', async route => {
    saveCalled = true
    await route.fulfill({ status: 200, contentType: 'application/json', body: json({ settings: { ...settings, webPort: '2995' } }, 'set') })
  })

  await page.goto('/app/settings')
  await expect(page.getByRole('heading', { name: '设置' })).toBeVisible()
  await expect(page.getByText('流量过期时限')).toHaveCount(0)
  const port = page.getByLabel('端口').first()
  await port.fill('2995')
  await page.getByRole('button', { name: '保存' }).click()
  await expect.poll(() => saveCalled).toBe(true)
})

test('VPS traffic settings explain accounting mode and billing timezone', async ({ page }) => {
  await installBaseMocks(page, true)
  await page.route('**/api/settings**', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: json(settings),
  }))

  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/app/settings')
  await page.getByRole('tab', { name: 'VPS 流量' }).click()
  await expect(page.getByText(/TX 只计本机发出的流量/)).toBeVisible()
  await expect(page.getByText(/月度周期使用 Asia\/Shanghai 时区/)).toBeVisible()
})

test('aggregate settings show skipped upstream sources without exposing addresses', async ({ page }) => {
  await installBaseMocks(page, true)
  const fingerprint = 'a'.repeat(64)
  let statusFingerprint = fingerprint
  await page.route('**/api/settings**', route => route.fulfill({
    status: 200, contentType: 'application/json', headers: { 'X-Nova-Aggregate-Sources-Fingerprint': fingerprint },
    body: json({ ...settings, subMode: 'master', subMasterSources: 'https://first.example/sub\nhttps://second.example/sub?token=secret' }),
  }))
  await page.route('**/api/aggregate-source-status**', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: json({ checkedAt: '2026-12-15T00:00:00Z', format: 'clash', skipped: [{ index: 2, reason: 'unavailable' }], sourceFingerprint: statusFingerprint }),
  }))

  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/app/settings')
  await page.getByRole('tab', { name: '订阅', exact: true }).click()
  await expect(page.getByText('最近一次请求跳过了上游来源 2。')).toBeVisible()
  await expect(page.getByText(/客户端更新时可能移除缺失节点/)).toBeVisible()
  const sources = page.getByLabel('主模式上游订阅地址')
  statusFingerprint = 'b'.repeat(64)
  await page.getByRole('button', { name: '刷新来源状态' }).click()
  await expect(page.getByText('当前来源配置暂无最近请求状态。')).toBeVisible()
  await expect(sources).toHaveValue(/first\.example/)
  await sources.fill('https://changed.example/sub')
  await expect(page.getByText('当前来源配置暂无最近请求状态。')).toBeVisible()
})
