import { expect, test } from '@playwright/test'
import { login } from '../lib/auth'
import { viewer } from '../lib/deploy'
import { createDrop, write } from '../lib/drops'
import { baseURL, dropURL } from '../lib/urls'
import { fixtureDir, runId, zipDir } from '../lib/zip'

test('admin retention changes require the revision shown in the open drop', async ({ page }) => {
  const slug = `e2e-${runId}-lifetime`
  const path = `/api/v1/drops/${slug}`
  await login(page, 'admin@example.com')
  await createDrop(page.request, slug, zipDir(fixtureDir, { 'index.html': 'Report' }), 'retention=30d')
  try {
    await page.goto('/admin/drops')
    const open = page.getByRole('button', { name: slug, exact: true })
    const info = page.getByRole('dialog', { name: slug })
    const save = async () => {
      await info.getByText('Forever', { exact: true }).click()
      const response = page.waitForResponse((r) => r.url().endsWith(`/admin/drops/${slug}/retention`))
      await info.getByRole('button', { name: 'Save' }).click()
      return response
    }
    await open.click()
    await expect(info).toBeVisible()
    // Another tab renews the same policy, changing only the deadline.
    expect((await write(page.request, 'PATCH', path, { retention: '30d' })).status()).toBe(200)
    expect((await save()).status()).toBe(409)
    await expect(info.getByRole('alert')).toContainText('Refresh and try again')
    await page.reload()
    await open.click()
    const saved = await save()
    expect(saved.status()).toBe(200)
    expect((await saved.json()).expiresAt).toBeNull()
  } finally {
    await write(page.request, 'DELETE', path)
  }
})

test('archive reserves the address, restore restarts its lifetime and permanent deletion releases it', async ({ page }) => {
  const slug = `e2e-${runId}-archive`
  const path = `/api/v1/drops/${slug}`
  const url = dropURL(slug)
  const zip = zipDir(fixtureDir, { 'index.html': '<h1>Published report</h1>' })
  await login(page, 'admin@example.com')
  await createDrop(page.request, slug, zip, 'retention=30d')
  try {
    const before = await (await page.request.get(`${baseURL}${path}`)).json()
    const preview = async () => (await (await page.request.get(`${baseURL}${path}/deploys`)).json()).items[0].previewUrl as string
    const saved = await preview()
    expect((await page.request.get(saved)).status()).toBe(200)
    const visit = await page.context().newPage()
    await visit.goto(url)
    await expect(visit.getByText('Published report')).toBeVisible()
    await page.goto(`/drops/${slug}#settings`)
    const settings = viewer(page, slug)
    const actions = settings.getByRole('group', { name: 'Drop actions' })
    const archiveButton = actions.getByRole('button', { name: 'Archive', exact: true })
    const deleteButton = actions.getByRole('button', { name: 'Delete…' })
    await expect(archiveButton).toBeVisible()
    await archiveButton.click()
    const inline = settings.getByRole('group', { name: `Confirm archiving ${slug}` })
    await expect(inline).toContainText('reserved')
    await expect(deleteButton).toHaveCount(0)
    await expect(inline.getByRole('button', { name: 'Cancel' })).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(inline).toHaveCount(0)
    await expect(archiveButton).toBeFocused()
    await deleteButton.click()
    await expect(actions.getByRole('textbox', { name: `Type ${slug} to confirm` })).toBeFocused()
    await expect(archiveButton).toHaveCount(0)
    await actions.getByRole('button', { name: 'Cancel' }).click()
    await expect(deleteButton).toBeFocused()
    await archiveButton.click()
    const archive = page.waitForResponse((r) => r.url().endsWith(`${path}/archive`))
    await inline.getByRole('button', { name: 'Archive', exact: true }).click()
    expect((await archive).status()).toBe(200)
    await expect(settings).toBeHidden()
    await visit.reload()
    await expect(visit.getByText('This drop is archived')).toBeVisible()
    await expect(visit.getByText('Published report')).toHaveCount(0)
    expect((await (await page.request.get(`${baseURL}/api/v1/slugs/${slug}`)).json()).available).toBe(false)
    await page.goto('/admin/drops')
    await page.getByRole('group', { name: 'Filter by state' }).getByRole('button', { name: /^Archived/ }).click()
    await page.getByRole('button', { name: slug, exact: true }).click()
    const info = page.getByRole('dialog', { name: slug })
    await expect(info.getByText('Automatic deletion')).toBeVisible()
    await expect(info.getByText('Open website')).toHaveCount(0)
    await info.getByRole('button', { name: 'Restore…' }).click()
    const restore = page.getByRole('dialog', { name: `Restore ${slug}?` })
    await expect(restore).toContainText('30 days')
    const response = page.waitForResponse((r) => r.url().endsWith(`${path}/restore`))
    await restore.getByRole('button', { name: 'Restore', exact: true }).click()
    const restored = await (await response).json()
    expect(restored.currentDeploy.id).toBe(before.currentDeploy.id)
    expect((await page.request.get(saved)).status()).toBe(404)
    const fresh = await preview()
    expect(fresh).not.toBe(saved)
    expect((await page.request.get(fresh)).status()).toBe(200)
    expect(Date.parse(restored.expiresAt)).toBeGreaterThan(Date.parse(before.expiresAt))
    expect(Date.parse(restored.expiresAt) - Date.parse(restored.updatedAt)).toBe(30 * 86400000)
    await visit.reload()
    await expect(visit.getByText('Published report')).toBeVisible()

    await page.goto('/mine')
    await page.getByRole('button', { name: `Actions for ${slug}` }).click()
    await page.getByRole('menuitem', { name: 'Archive…' }).click()
    const dialog = page.getByRole('dialog', { name: `Archive ${slug}?` })
    await dialog.getByRole('button', { name: 'Archive', exact: true }).click()
    await page.getByRole('button', { name: 'View archived' }).click()
    const card = page.getByRole('article', { name: new URL(url).host })
    await card.hover()
    await expect(card.getByRole('button', { name: /Actions for/ })).toHaveCount(0)
    await card.getByRole('button', { name: `Delete ${slug} forever` }).click()
    const confirm = page.getByRole('dialog', { name: `Delete ${slug} forever?` })
    const remove = confirm.getByRole('button', { name: 'Delete forever' })
    await expect(remove).toBeDisabled()
    await confirm.getByRole('textbox').fill(slug)
    await remove.click()
    await expect(confirm).toBeHidden()
    await expect(card).toHaveCount(0)
    expect((await (await page.request.get(`${baseURL}/api/v1/slugs/${slug}`)).json()).available).toBe(true)
    await visit.close()
  } finally {
    const list = await (await page.request.get(`${baseURL}/api/v1/drops?state=archived&limit=200`)).json()
    const item = list.items.find((d: { slug: string }) => d.slug === slug)
    if (item?.archiveRevision) await write(page.request, 'DELETE', `${path}/archive?revision=${item.archiveRevision}`)
    else await write(page.request, 'DELETE', path)
  }
})
