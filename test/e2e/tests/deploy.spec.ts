import { expect, test } from '@playwright/test'
import { login } from '../lib/auth'
import { deployZip, uploadVersion, versionRow, viewer } from '../lib/deploy'
import { deleteDropIfPresent } from '../lib/drops'
import { dropURL } from '../lib/urls'
import { fixtureDir, folderOf, runId, zipDir } from '../lib/zip'

const slug = `e2e-${runId}-drop`
const url = dropURL(slug)
// A name of its own, so the drop's card can be found by it: every drop of the fixture would
// otherwise be named after the fixture page's title.
const name = `Deploy lifecycle ${runId}`
const firstNote = 'Initial layout'
const secondNote = 'Updated header & footer (#2) '.padEnd(200, 'x')

test.describe.serial('deploy lifecycle', () => {
  // The drop is deleted by the last test as part of what that test asserts, but only if the file
  // gets that far: a failure anywhere after the deploy skips the rest of a serial file, and the
  // third test keeps the drop forever, so what would be left behind is a drop that never expires.
  // This runs whatever the tests did, and finding nothing to delete is one of the outcomes it expects.
  test.afterAll(async ({ browser }) => {
    await deleteDropIfPresent(browser, slug)
  })

  test('drop a zip, wait for live, open the drop', async ({ page, context }) => {
    await login(page, 'admin@example.com')
    await deployZip(page, { slug, zip: zipDir(fixtureDir), retention: '1 day', name, note: firstNote })

    // The new drop is a card on Home, and its card opens the viewer at the drop's own address.
    await page.getByRole('button', { name: 'Search drops' }).click()
    await page.getByRole('searchbox', { name: 'Search drops' }).fill(slug)
    await page.getByRole('link', { name, exact: true }).click()
    await expect(page).toHaveURL(new RegExp(`/drops/${slug}$`))
    const v = viewer(page, slug)
    const open = v.getByRole('link', { name: 'Open website' })
    await expect(open).toHaveAttribute('href', url)

    const [drop] = await Promise.all([context.waitForEvent('page'), open.click()])
    await drop.waitForLoadState()
    await expect(drop.locator('body')).toContainText('dropshelf fixture')
    expect(await drop.evaluate(() => document.body.dataset.loaded)).toBe('true')
    await drop.close()

    // A day of retention, as asked for in the dialog: Stays online says so, and when it goes offline.
    await v.getByRole('tab', { name: 'Settings' }).click()
    const keep = v.getByRole('radiogroup', { name: 'Stays online' })
    await expect(keep.getByRole('radio', { name: '1 day', exact: true })).toBeChecked()
    // The drop's real end sits on the heading row, with when it goes offline as its title.
    await expect(v.getByText(/^Until /)).toHaveAttribute('title', /^Goes offline /)
  })

  test('a new version keeps the address and each version keeps its own note', async ({ page }) => {
    await login(page, 'admin@example.com')
    await uploadVersion(page, slug, folderOf(fixtureDir, { 'index.html': '<h1>second version</h1>' }), 2, secondNote)
    // page.request carries this context's cookies, which is what the drop host asks for: an
    // anonymous request to a drop would be redirected to sign in rather than served.
    const res = await page.request.get(`${url}/`)
    expect(res.status()).toBe(200)
    expect(await res.text()).toContain('second version')
    const v = viewer(page, slug)
    await expect(versionRow(v, 1)).not.toContainText('Published')

    // Reopen both notes on a phone. Even a long unbroken word must fit, including
    // when the button is too close to the bottom for the note to open below it.
    await page.setViewportSize({ width: 320, height: 680 })
    await page.reload()
    for (const [n, note] of [[1, firstNote], [2, secondNote]] as const) {
      await versionRow(v, n).getByRole('button', { name: `Note on v${n}` }).click()
      const popover = v.getByRole('note')
      await expect(popover).toContainText(note)
      await expect(popover).toBeInViewport({ ratio: 1 })
      expect(await popover.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
      await page.keyboard.press('Escape')
      await expect(v.getByRole('note')).toHaveCount(0)
    }
  })

  test('extend retention to forever', async ({ page }) => {
    await login(page, 'admin@example.com')
    await page.goto(`/drops/${slug}#keep`)
    const keep = viewer(page, slug).getByRole('radiogroup', { name: 'Stays online' })
    const saved = page.waitForResponse((r) => r.url().endsWith(`/api/v1/drops/${slug}`) && r.request().method() === 'PATCH')
    // The viewer's choices are a segmented radio group of buttons, pressed directly.
    await keep.getByRole('radio', { name: 'Forever', exact: true }).click()
    expect((await saved).ok()).toBe(true)
    await expect(keep.getByRole('radio', { name: 'Forever', exact: true })).toBeChecked()
    // Kept forever, there is no end to show on the heading row.
    await expect(viewer(page, slug).getByText(/^Until /)).toHaveCount(0)
    // What the server kept, rather than what the control shows: a fresh read of the drop says forever.
    await page.reload()
    await expect(viewer(page, slug).getByRole('radiogroup', { name: 'Stays online' }).getByRole('radio', { name: 'Forever' })).toBeChecked()
  })

  test('delete, then the drop answers with the branded 404', async ({ page }) => {
    await login(page, 'admin@example.com')
    await page.goto(`/drops/${slug}#settings`)
    // Delete this drop is the last section of Settings; it waits until the drop's name is typed.
    await viewer(page, slug).getByRole('button', { name: 'Delete…' }).click()
    const confirm = page.getByRole('form', { name: `Confirm deleting ${slug}` })
    await expect(confirm).toContainText('This cannot be undone.')
    await expect(confirm.getByRole('button', { name: 'Delete forever' })).toBeDisabled()
    await confirm.getByRole('textbox', { name: `Type ${slug} to confirm` }).fill(slug)
    const deleted = page.waitForResponse((r) => r.url().endsWith(`/api/v1/drops/${slug}`) && r.request().method() === 'DELETE')
    await confirm.getByRole('button', { name: 'Delete forever' }).click()
    expect((await deleted).status()).toBe(204)
    await expect(confirm).toBeHidden()
    // Deleting closes the viewer: it does not stay on the address to say there is no such drop.
    await expect(page.getByRole('dialog', { name: new RegExp(slug) })).toHaveCount(0)
    await expect(page).not.toHaveURL(new RegExp(`/drops/${slug}`))
    await expect(page.getByText(`There is no drop called ${slug}`)).toHaveCount(0)
    // The drop is gone from Home. Searching for it is how this waits for the listing to have loaded:
    // the empty state is rendered only from a successful read, so it is the list itself saying none.
    await page.goto('/')
    await page.getByRole('button', { name: 'Search drops' }).click()
    await page.getByRole('searchbox', { name: 'Search drops' }).fill(slug)
    await expect(page.getByText(`No drops match “${slug}”`)).toBeVisible()
    await expect(page.getByRole('link', { name, exact: true })).toHaveCount(0)
    // One request, not a poll. The five-second slug cache bounds only how stale other replicas are:
    // the replica that handled the delete invalidated its own entry inside the request, before the
    // 204 the sheet closed on, and this stack runs one replica (internal/server/app.go and
    // internal/api/drops.go's deleteDrop).
    const res = await page.request.get(`${url}/`)
    expect(res.status()).toBe(404)
    // The named page rather than the generic one: the drop host resolves a slug with
    // DropRepo.GetBySlugIncludingDeleted, so a soft-deleted row still answers and says what happened
    // to the drop. The visitor is authenticated before the slug is looked at, so this is only ever
    // shown to a member, and spec 12 already lets any member read any drop. The wording is the
    // server's own (internal/serve/templates/notfound.html); once the reaper purges the row the
    // generic page returns, which is why this is asserted here and not a minute later.
    expect(await res.text()).toContain('This drop was deleted')
  })
})
