import { test, expect } from '@playwright/test'
import { startApplicationRuntime, type ApplicationRuntime } from './applicationRuntime'

let rt: ApplicationRuntime
test.beforeAll(async () => {
  test.setTimeout(300_000)
  rt = await startApplicationRuntime()
})
test.afterAll(async () => { await rt?.close() })

test('notebook workbench retains section editor, test input and call input across views (C2/C3/C4)', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  const ar = await rt.client.post('/api/v1/applications', { data: { name: 'Notebook workbench' } })
  expect(ar.ok(), await ar.text()).toBeTruthy()
  const id = (await ar.json()).application.id
  await page.goto(`${rt.viteURL}/applications/${id}`)
  const tabs = page.getByRole('tablist', { name: 'Application views' })
  const editor = tabs.getByRole('tab', { name: 'Editor', exact: true })

  const main = page.locator('[aria-label="Application section main"] .cm-content')
  await expect(main).toContainText('def main(input)')
  await page.evaluate(() => { (window as unknown as { workbenchEditor: Element | null }).workbenchEditor = document.querySelector('[aria-label="Application section main"] .cm-content') })
  await main.click()
  await page.keyboard.press('ControlOrMeta+End')
  await page.keyboard.insertText('\n# keep this edit')

  await page.getByRole('button', { name: 'Test', exact: true }).click()
  await page.locator('#app-input').fill('{"name":"keep draft input"}')
  await page.getByTestId('app-run').click()
  await expect(page.locator('[aria-label="Test notebook"] .app-out-pre')).toContainText('keep draft input')

  await tabs.getByRole('tab', { name: 'Invoke', exact: true }).click()
  await expect(page).toHaveURL(/view=invoke/)
  await expect(page.getByRole('button', { name: 'Send', exact: true })).toBeDisabled()
  await page.locator('#app-call-input').fill('{"name":"keep call input"}')
  await expect(page.getByRole('button', { name: 'Run', exact: true })).toHaveCount(0)
  const requestTabs = page.getByRole('tablist', { name: 'Request' })
  const auth = requestTabs.getByRole('tab', { name: 'Auth', exact: true })
  await auth.click()
  await expect(editor).toBeInViewport()
  await editor.click()
  await expect(main).toBeVisible()
  await expect(page.locator('#app-input')).toHaveValue('{"name":"keep draft input"}')

  await page.getByRole('button', { name: 'Settings', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Notebook settings' })).toBeVisible()
  await editor.click()
  await expect(main).toBeVisible()
  await page.getByRole('button', { name: 'Graph', exact: true }).click()
  await expect(page).toHaveURL(/nbview=graph/)

  await tabs.getByRole('tab', { name: 'Invoke', exact: true }).click()
  await expect(auth).toHaveAttribute('aria-selected', 'true')
  await requestTabs.getByRole('tab', { name: 'Body', exact: true }).click()
  await tabs.getByRole('tab', { name: 'Activity', exact: true }).click()
  await expect(page.getByRole('region', { name: 'Runs table' })).toBeVisible()
  await page.goBack()
  await expect(page.locator('#app-call-input')).toHaveValue('{"name":"keep call input"}')
  await editor.click()
  await expect(main).toBeVisible()
  await expect(page).not.toHaveURL(/nbview=graph/)
  expect(await page.evaluate(() => (window as unknown as { workbenchEditor: Element }).workbenchEditor === document.querySelector('[aria-label="Application section main"] .cm-content'))).toBe(true)
  await expect(main).toContainText('keep this edit')
  await expect(page.locator('#app-input')).toHaveValue('{"name":"keep draft input"}')
  await page.screenshot({ path: '/tmp/calcside-workbench-desktop.png', fullPage: true })
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(main).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)).toBe(false)
  await page.screenshot({ path: '/tmp/calcside-workbench-mobile.png', fullPage: true })
  await page.setViewportSize({ width: 1440, height: 1000 })
  expect(errors).toEqual([])
})

test('application key modal exposes MCP development and keeps a stable frame', async ({ page }) => {
  const ar = await rt.client.post('/api/v1/applications', { data: { name: 'Key modal' } })
  expect(ar.ok(), await ar.text()).toBeTruthy()
  const id = (await ar.json()).application.id
  await page.goto(`${rt.viteURL}/applications/${id}?view=invoke`)
  const requestTabs = page.getByRole('tablist', { name: 'Request' })
  await requestTabs.getByRole('tab', { name: 'Auth', exact: true }).click()
  await page.getByRole('button', { name: 'Create API key', exact: true }).click()

  const dialog = page.getByRole('dialog', { name: 'Create application key' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole('radio', { name: /Invoke only/ })).toBeChecked()
  await page.waitForTimeout(300) // let the fixed 280ms entrance animation finish before measuring
  const before = await dialog.boundingBox()
  expect(before).not.toBeNull()

  await dialog.getByRole('radio', { name: /Agent development/ }).click()
  await expect(dialog).toContainText('Application MCP endpoint')
  await expect(dialog).toContainText(`/mcp/applications/${id}`)
  const selected = await dialog.boundingBox()
  expect(selected?.width).toBe(before?.width)
  expect(selected?.height).toBe(before?.height)

  await dialog.getByRole('button', { name: 'Create key', exact: true }).click()
  await expect(dialog).toContainText('Shown once')
  await expect(dialog).toContainText('MCP endpoint:')
  await expect(dialog.getByRole('button', { name: 'Claude Code', exact: true })).toBeVisible()
  const created = await dialog.boundingBox()
  expect(created?.width).toBe(before?.width)
  expect(created?.height).toBe(before?.height)
})


test('global key modal offers application development and keeps a stable frame', async ({ page }) => {
  const ar = await rt.client.post('/api/v1/applications', { data: { name: 'Global key modal' } })
  expect(ar.ok(), await ar.text()).toBeTruthy()
  const app = (await ar.json()).application
  await page.goto(`${rt.viteURL}/workspace/keys`)
  await page.getByRole('button', { name: 'New key', exact: true }).click()

  const dialog = page.getByRole('dialog', { name: 'New API key' })
  await expect(dialog).toBeVisible()
  await expect(dialog.getByRole('radio', { name: /Application development/ })).toBeVisible()
  await page.waitForTimeout(300) // let the fixed 280ms entrance animation finish before measuring
  const before = await dialog.boundingBox()
  expect(before).not.toBeNull()

  await dialog.getByRole('radio', { name: /Application development/ }).click()
  const picker = dialog.getByRole('combobox', { name: 'Application' })
  await expect(picker).toBeVisible()
  await picker.click()
  await page.getByRole('option', { name: 'Global key modal', exact: true }).click()
  await dialog.locator('input').first().fill('global app development')
  const selected = await dialog.boundingBox()
  expect(selected?.width).toBe(before?.width)
  expect(selected?.height).toBe(before?.height)

  await dialog.getByRole('button', { name: 'Create', exact: true }).click()
  await expect(dialog).toContainText('MCP endpoint:')
  await expect(dialog).toContainText(`/mcp/applications/${app.id}`)
  const created = await dialog.boundingBox()
  expect(created?.width).toBe(before?.width)
  expect(created?.height).toBe(before?.height)
})

test('section shortcuts switch views and Request focus is keyboard-only', async ({ page }) => {
  const created = await rt.client.post('/api/v1/applications', { data: { name: 'Section shortcuts' } })
  expect(created.ok()).toBeTruthy()
  const id = (await created.json()).application.id
  await page.goto(`${rt.viteURL}/applications/${id}`)
  const views = page.getByRole('tablist', { name: 'Application views' })
  const editor = views.getByRole('tab', { name: 'Editor', exact: true })
  await expect(editor).toBeVisible()

  for (const [name, key] of [['Invoke', '2'], ['Activity', '3'], ['Editor', '1']]) {
    const tab = views.getByRole('tab', { name, exact: true })
    await expect(tab).toHaveAttribute('title', `${name} (Alt+${key})`)
    await expect(tab).toHaveAttribute('aria-keyshortcuts', `Alt+${key}`)
    await page.keyboard.press(`Alt+${key}`)
    await expect(tab).toHaveAttribute('aria-selected', 'true')
    await expect(tab).toBeFocused()
  }

  await page.keyboard.press('Alt+2')
  const request = page.getByRole('tablist', { name: 'Request' })
  const auth = request.getByRole('tab', { name: 'Auth' })
  await auth.click()
  await expect(auth).toHaveCSS('outline-style', 'none')
  await page.keyboard.press('ArrowLeft')
  await expect(request.getByRole('tab', { name: 'Code' })).toBeFocused()
  await page.keyboard.press('ArrowRight')
  await expect(auth).toBeFocused()
  await expect(auth).toHaveCSS('outline-style', 'solid')
})

test('view routing: unknown view falls back to the notebook tab and params survive (C4)', async ({ page }) => {
  const ar = await rt.client.post('/api/v1/applications', { data: { name: 'Routes' } })
  expect(ar.ok()).toBeTruthy()
  const id = (await ar.json()).application.id
  const tabs = page.getByRole('tablist', { name: 'Application views' })
  await page.goto(`${rt.viteURL}/applications/${id}?view=invoke`)
  await expect(tabs.getByRole('tab', { name: 'Invoke', exact: true })).toHaveAttribute('aria-selected', 'true')
  await page.goto(`${rt.viteURL}/applications/${id}?view=unknown&keep=1`)
  await expect(tabs.getByRole('tab', { name: 'Editor', exact: true })).toHaveAttribute('aria-selected', 'true')
  await tabs.getByRole('tab', { name: 'Invoke', exact: true }).click()
  await expect(page).toHaveURL(/keep=1/)
})

test('published invoke retains output across views and shows failures in place (C2/P5/F3)', async ({ page }) => {
  const cr = await rt.client.post('/api/v1/applications', { data: { name: 'Invoke workbench' } })
  const app = (await cr.json()).application
  const preview = await rt.client.post(`/api/v1/applications/${app.id}/publish/preview`, { data: { version: app.version } })
  const review = await preview.json()
  const pub = await rt.client.post(`/api/v1/applications/${app.id}/publish`, {
    data: { version: app.version, expected_base: '', candidate: review.candidate.digest },
  })
  expect(pub.ok()).toBeTruthy()
  await expect.poll(async () => (await (await rt.client.get(`/api/v1/applications/${app.id}`)).json()).application.status,
    { timeout: 30_000 }).toBe('ready')
  await page.goto(`${rt.viteURL}/applications/${app.id}?view=invoke`)
  const tabs = page.getByRole('tablist', { name: 'Application views' })
  await page.getByRole('button', { name: 'Send', exact: true }).click()
  await expect(page.getByRole('tabpanel', { name: 'Invoke', exact: true }).locator('.app-invoke-output > .wb-pane-body > .app-out-pre')).toContainText('Hello, world')
  await tabs.getByRole('tab', { name: 'Editor', exact: true }).click()
  await tabs.getByRole('tab', { name: 'Invoke', exact: true }).click()
  await expect(page.getByRole('tabpanel', { name: 'Invoke', exact: true }).locator('.app-invoke-output > .wb-pane-body > .app-out-pre')).toContainText('Hello, world')
  await page.route(`**/api/v1/applications/${app.id}/invoke`, (route) => route.fulfill({
    status: 400, contentType: 'application/json',
    body: '{"error":{"code":"bad_request","message":"Invalid invocation test input"}}',
  }))
  await page.getByRole('button', { name: 'Send', exact: true }).click()
  await expect(page.getByText('Invalid invocation test input', { exact: true })).toBeVisible()
})
