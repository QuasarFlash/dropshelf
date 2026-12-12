import { expect, test } from '@playwright/test'
import { login } from '../lib/auth'
import { createDrop, write } from '../lib/drops'
import { fixtureDir, runId, zipDir } from '../lib/zip'

test('a grouped change request on another page fits the narrow desktop panel', async ({ page }) => {
  const slug = `e2e-${runId}-pin-layout`
  const path = `/api/v1/drops/${slug}`
  await login(page, 'admin@example.com')
  try {
    await createDrop(page.request, slug, zipDir(fixtureDir, { 'agenda/index.html': '<p id="a">Start</p><p id="b">Finish</p>' }))
    const comment = await write(page.request, 'POST', `${path}/comments`, {
      body: 'Add the times', changeRequest: true,
      anchor: { path: '/agenda', selector: '#a', tag: 'p', text: 'Start', additional: [{ path: '/agenda', selector: '#b', tag: 'p', text: 'Finish' }] },
    })
    expect(comment.status(), await comment.text()).toBe(201)

    await page.setViewportSize({ width: 820, height: 900 })
    await page.goto(`/drops/${slug}#comments`)
    const item = page.locator('li[data-comment-id]').filter({ hasText: 'Add the times' })
    const chip = item.getByRole('button', { name: 'Show #1 on the page, 2 spots' })
    await expect(chip).toBeVisible()
    await expect(item).not.toContainText('/agenda')
    await chip.hover()
    await expect(page.getByRole('tooltip')).toHaveText('Show 2 spots on the page')
    await expect(item.getByText('admin', { exact: true })).toBeVisible()
    await item.hover()
    const resolve = item.getByRole('button', { name: /Resolve .* comment/ })
    const row = (await item.boundingBox())!
    const button = (await resolve.boundingBox())!
    expect(button.x + button.width).toBeLessThanOrEqual(row.x + row.width)
    await resolve.click()
    await expect(item.getByRole('button', { name: /Reopen .* comment/ })).toBeVisible()
  } finally {
    const gone = await write(page.request, 'DELETE', path)
    expect([204, 404], `cleanup of ${slug} answered ${gone.status()}`).toContain(gone.status())
  }
})
