import { expect, type Locator, type Page } from '@playwright/test'
import { dropURL } from './urls'

/**
 * pickRetention chooses one of the retention selector's chips, wherever the selector is: the deploy
 * dialog's optional settings or Online availability in the viewer's Settings tab.
 *
 * The radio carries the accessible name and is the thing to assert on, but it is sr-only, so the
 * label drawn around it is what takes the pointer. Clicking the label is what a person does, and
 * Playwright refuses to click the input itself because the label intercepts the event. The parent of
 * the input is that label ("..", which Playwright reads as XPath).
 */
export async function pickRetention(scope: Page | Locator, name: string) {
  const radio = scope.getByRole('radio', { name, exact: true })
  await radio.locator('..').click()
  await expect(radio).toBeChecked()
}

/**
 * online is the dashboard's own word that an upload went live: the sr-only live region the deploy
 * provider keeps in the shell says "<slug> is online at <host>" from the moment the deploy is live
 * until the next upload. The toast says it too, but a toast leaves after six seconds, and a wait
 * that can miss its signal is a flake.
 */
export function online(page: Page, slug: string): Locator {
  return page.getByRole('status').filter({ hasText: `${slug} is online at ${new URL(dropURL(slug)).host}` })
}

/**
 * deployZip puts a zip online through the dashboard, the way a person does: the zip goes into the
 * shell's zip picker, the "New drop" dialog opens with the address, which is filled and
 * checked, the optional settings are changed when asked for, and Publish sends it. It returns
 * once the dashboard says the drop is live.
 */
export async function deployZip(page: Page, opts: { slug: string; zip: Buffer; retention?: string; name?: string; note?: string }) {
  await page.getByTestId('zip-input').setInputFiles({ name: 'site.zip', mimeType: 'application/zip', buffer: opts.zip })
  const dialog = page.getByRole('dialog', { name: 'New drop' })
  await dialog.getByRole('textbox', { name: 'Address' }).fill(opts.slug)
  await expect(dialog.getByText('Available', { exact: true })).toBeVisible()
  if (opts.retention !== undefined) await pickRetention(dialog, opts.retention)
  if (opts.name !== undefined) await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(opts.name)
  if (opts.note !== undefined) await dialog.getByRole('textbox', { name: /Version note/ }).fill(opts.note)
  await dialog.getByRole('button', { name: 'Publish', exact: true }).click()
  await expect(dialog).toBeHidden()
  await expect(online(page, opts.slug)).toHaveCount(1, { timeout: 60_000 })
}

/** viewer is the drop's viewer dialog, which is labelled by the drop's address. */
export function viewer(page: Page, slug: string): Locator {
  return page.getByRole('dialog', { name: new URL(dropURL(slug)).host })
}

/**
 * versionRow is the row of the viewer's version list whose number is exactly "v<n>".
 *
 * Filtering on that label rather than matching the row's text, which is every part of the row run
 * together. "v1" is a substring of "v10", and the rest of the row carries a byte count and a relative
 * time, so a loose match would select the right row here by luck and the wrong one as soon as a drop
 * has ten versions.
 */
export function versionRow(scope: Locator, n: number): Locator {
  return scope
    .getByRole('list', { name: 'Versions' })
    .getByRole('listitem')
    .filter({ has: scope.page().getByText(`v${n}`, { exact: true }) })
}

/**
 * uploadVersion uploads a folder as version n of a drop through the dashboard and makes it live.
 * New version opens a dialog for the files and an optional note. Upload draft adds the version to
 * the timeline, where #versions opens both folds. The draft row's own Publish publishes it, and
 * this returns once the list says version n is Published.
 * No reload: the list refreshing by itself is part of what this checks.
 */
export async function uploadVersion(page: Page, slug: string, folder: string, n: number, note?: string) {
  await page.goto(`/drops/${slug}#versions`)
  const v = viewer(page, slug)
  await v.getByRole('button', { name: 'New version' }).click()
  const dialog = page.getByRole('dialog', { name: `New version of ${slug}` })
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), dialog.getByRole('button', { name: 'Choose a folder' }).click()])
  await chooser.setFiles(folder)
  if (note !== undefined) await dialog.getByRole('textbox', { name: /Version note/ }).fill(note)
  await dialog.getByRole('button', { name: 'Upload draft' }).click()
  const row = versionRow(v, n)
  await expect(row).toContainText('Draft', { timeout: 60_000 })
  await expect(row.getByRole('button', { name: `Note on v${n}` })).toHaveCount(note ? 1 : 0)
  await row.getByRole('button', { name: `Publish version v${n}` }).click()
  await expect(row).toContainText('Published')
}
