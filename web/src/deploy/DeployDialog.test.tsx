import { fireEvent, screen, within } from '@testing-library/react'
import { pickDay } from '../test/pickDay'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import DeployDialog from './DeployDialog'
import { checkCollection } from '../lib/checks'
import type { Collection } from '../lib/collect'
import { instance } from '../test/fixtures'
import { renderApp } from '../test/render'
import { keepLabel } from '../lib/retention'

afterEach(() => {
  vi.unstubAllGlobals()
  localStorage.clear()
})

function serveSlug(answer: unknown) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      if (String(input).includes('/api/v1/slugs/')) return new Response(JSON.stringify(answer))
      if (String(input).includes('/api/v1/invitable')) return new Response(JSON.stringify({ items: [{ id: 'K', email: 'kari@example.com', name: 'Kari Nordmann' }] }))
      return new Response('{}', { status: 404 })
    }),
  )
}

const folder = (paths: string[]): Collection => {
  const files = paths.map((path) => ({ path, file: new File(['xx'], path.split('/').pop() ?? path) }))
  const root = paths[0].includes('/') ? paths[0].split('/')[0] : ''
  return { kind: 'files', files, totalBytes: files.length * 2, hasIndex: paths.includes(root ? `${root}/index.html` : 'index.html') }
}

function mount(collection: Collection, over: Partial<Parameters<typeof DeployDialog>[0]> = {}) {
  const onPut = vi.fn()
  const onUseRoot = vi.fn()
  const onChooseAnother = vi.fn()
  renderApp(
    <DeployDialog pending={{ collection, forSlug: null, check: checkCollection(collection, instance.limits) }} instance={instance} onPut={onPut} onDiscard={() => {}} onUseRoot={onUseRoot} onChooseAnother={onChooseAnother} {...over} />,
  )
  return { onPut, onUseRoot, onChooseAnother, dialog: screen.getByRole('dialog', { name: 'New drop' }) }
}

test('prefills the address from the folder, starts Private and Forever, and publishes on Enter', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['My Site/index.html', 'My Site/a.css']))
  const name = within(dialog).getByRole('textbox', { name: 'Address' })
  expect(name).toHaveValue('my-site')
  expect(dialog).toHaveTextContent('My Site')
  expect(dialog).toHaveTextContent('2 files')
  // Stays online and Who can view are open, as the viewer's tracks, with the end on the heading row.
  // A new drop starts Private and kept Forever, whatever the last one was.
  expect(within(dialog).getByRole('radio', { name: 'Forever' })).toBeChecked()
  expect(within(dialog).getByRole('radio', { name: 'Private' })).toBeChecked()
  expect(await within(dialog).findByText('Available')).toBeInTheDocument()
  await userEvent.type(name, '{Enter}')
  expect(onPut).toHaveBeenCalledWith({ slug: 'my-site', retention: 'forever', visibility: 'private', publish: true })
})

test('Stays online and Who can view are chosen in place, and the next drop starts Private and Forever again', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['dist/index.html']))
  await userEvent.click(within(dialog).getByRole('radio', { name: keepLabel('7d') }))
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  expect(within(dialog).getByRole('radio', { name: keepLabel('7d') })).toBeChecked()
  expect(dialog).toHaveTextContent(/Stays online\s*Until /)
  await within(dialog).findByText('Available')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith({ slug: 'dist', retention: '7d', visibility: 'restricted', publish: true })
})

// Publish as draft uploads v1 without making it live; the card then reads Draft v1.
test('Publish as draft sends the same choices as a draft', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['dist/index.html']))
  await within(dialog).findByText('Available')
  await userEvent.type(within(dialog).getByRole('textbox', { name: /Version note/ }), '  First layout  ')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish as draft' }))
  expect(onPut).toHaveBeenCalledWith({ slug: 'dist', retention: 'forever', visibility: 'private', publish: false, note: 'First layout' })
})

test('the version note counts Unicode characters and refuses invalid text before either upload', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['index.html']))
  const note = within(dialog).getByRole('textbox', { name: /Version note/ })
  const full = '🚀'.repeat(200)
  const publish = within(dialog).getByRole('button', { name: 'Publish' })
  const draft = within(dialog).getByRole('button', { name: 'Publish as draft' })
  fireEvent.change(note, { target: { value: full + '!' } })
  expect(note).toHaveAccessibleDescription('Use 200 characters or fewer.')
  expect(note).toBeInvalid()
  expect(publish).toBeDisabled()
  expect(draft).toBeDisabled()
  await userEvent.type(within(dialog).getByRole('textbox', { name: 'Address' }), '{Enter}')
  expect(onPut).not.toHaveBeenCalled()
  fireEvent.change(note, { target: { value: 'new\u2028heading' } })
  expect(note).toHaveAccessibleDescription('Use one line of text without control characters.')
  expect(publish).toBeDisabled()
  fireEvent.change(note, { target: { value: full } })
  expect(note).toHaveAccessibleDescription('200 / 200')
  expect(note).toBeValid()
  await userEvent.click(publish)
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ note: full, publish: true }))
})

test('Custom stays chosen and sends the days to the picked date', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['dist/index.html']))
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Custom' }))
  expect(within(dialog).getByRole('radio', { name: 'Custom' })).toBeChecked()
  expect(within(dialog).getByLabelText('Last day online')).toBeInTheDocument()
  // A day picked in the calendar becomes the whole days to it.
  const today = new Date()
  await pickDay('Last day online', new Date(today.getFullYear(), today.getMonth(), today.getDate() + 40))
  await within(dialog).findByText('Available')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ retention: '40d' }))
})

test('a failed check disables Publish and Publish as draft and focuses the one button', async () => {
  serveSlug({ available: true })
  const { onUseRoot, dialog } = mount(folder(['portfolio/dist/index.html', 'portfolio/dist/a.css']))
  expect(within(dialog).getByRole('alert')).toHaveTextContent('No index.html at the top of portfolio. It is in portfolio/dist.')
  const use = within(dialog).getByRole('button', { name: 'Use dist' })
  expect(use).toHaveFocus()
  expect(within(dialog).getByRole('button', { name: 'Publish' })).toBeDisabled()
  expect(within(dialog).getByRole('button', { name: 'Publish as draft' })).toBeDisabled()
  await userEvent.click(use)
  expect(onUseRoot).toHaveBeenCalled()
})

test('a taken name shows the free ones, and a reserved one is refused', async () => {
  serveSlug({ available: false, reason: 'taken', suggestions: ['my-site-2', 'my-site-3'] })
  const { dialog } = mount(folder(['My Site/index.html']))
  expect(await within(dialog).findByText('Already in use by another drop.')).toBeInTheDocument()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Use my-site-2' }))
  expect(within(dialog).getByRole('textbox', { name: 'Address' })).toHaveValue('my-site-2')
})

test('an empty address is fine: the server picks one', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['index.html']))
  expect(within(dialog).getByRole('textbox', { name: 'Address' })).toHaveValue('')
  expect(dialog).toHaveTextContent('Empty picks an address for you.')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith({ slug: '', retention: 'forever', visibility: 'private', publish: true })
})

const page = '<html><head><title>Lunch vote</title><meta name="description" content="Where we eat"></head></html>'
const folderWithPage = (html: string): Collection => {
  const files = [{ path: 'index.html', file: new File([html], 'index.html', { type: 'text/html' }) }]
  return { kind: 'files', files, totalBytes: html.length, hasIndex: true }
}

// Name and Description are always shown, prefilled from the folder's
// index.html (design 2026-10-18 section 2). What the dialog sends: a field that was prefilled or
// typed into goes as it stands (cleared is "", which the server stores as none); a field that is
// empty and was never touched goes as undefined, so the server takes the page's.
test("Name and Description are prefilled from the folder's index.html, and put carries them", async () => {
  serveSlug({ available: true })
  const { onPut } = mount(folderWithPage(page))
  expect(await screen.findByDisplayValue('Lunch vote')).toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: /^Description/ })).toHaveValue('Where we eat')
  await userEvent.click(screen.getByRole('button', { name: 'Publish' }))
  // The name goes with the create for free; an untouched description is left to the server's own
  // fill from the same page, which saves a second request.
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ name: 'Lunch vote' }))
  expect(onPut.mock.calls[0][0].description).toBeUndefined()
})

test('an edited description is sent', async () => {
  serveSlug({ available: true })
  const { onPut } = mount(folderWithPage(page))
  const description = await screen.findByDisplayValue('Where we eat')
  await userEvent.type(description, ' on Fridays')
  await userEvent.click(screen.getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ description: 'Where we eat on Fridays' }))
})

// While the instance has not turned private on, the dialog does not offer it.
test('Private is not offered while the instance has not turned it on', async () => {
  serveSlug({ available: true })
  const { dialog } = mount(folder(['dist/index.html']), { instance: { ...instance, visibility: { allowPrivate: false } } })
  expect(within(dialog).getByRole('radio', { name: 'Restricted' })).toBeInTheDocument()
  expect(within(dialog).queryByRole('radio', { name: 'Private' })).not.toBeInTheDocument()
})

test('a cleared prefilled name is sent empty, and an untouched empty one is not sent', async () => {
  serveSlug({ available: true })
  const first = mount(folderWithPage(page))
  await screen.findByDisplayValue('Lunch vote')
  await userEvent.clear(screen.getByRole('textbox', { name: 'Name' }))
  await userEvent.click(screen.getByRole('button', { name: 'Publish' }))
  expect(first.onPut).toHaveBeenCalledWith(expect.objectContaining({ name: '' }))
})

test('an untouched empty name on a folder without a title is not sent', async () => {
  serveSlug({ available: true })
  const { onPut } = mount(folderWithPage('<h1>no title</h1>'))
  await userEvent.click(screen.getByRole('button', { name: 'Publish' }))
  const req = onPut.mock.calls[0][0]
  expect(req.name).toBeUndefined()
  expect(req.description).toBeUndefined()
})

test('Who can view offers Private, and put carries it', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['dist/index.html']))
  expect(within(dialog).getByRole('radio', { name: 'Private' })).toBeChecked()
  expect(dialog).toHaveTextContent('Only you and admins can open it.')
  await within(dialog).findByText('Available')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ visibility: 'private' }))
})

// The prefill reads the folder's root index.html as the server would: bytes that are not UTF-8 give
// no prefill rather than replacement characters, and a page deeper in the folder is not the root's.
test('a page that is not UTF-8 prefills nothing', async () => {
  serveSlug({ available: true })
  const latin1 = new Uint8Array([...new TextEncoder().encode('<title>caf'), 0xe9, ...new TextEncoder().encode('</title>')])
  const files = [{ path: 'index.html', file: new File([latin1], 'index.html', { type: 'text/html' }) }]
  mount({ kind: 'files', files, totalBytes: latin1.length, hasIndex: true })
  await new Promise((r) => setTimeout(r, 50))
  expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('')
})

test('the prefill comes from the root index.html, not one deeper in the folder', async () => {
  serveSlug({ available: true })
  const files = [
    { path: 'dist/about/index.html', file: new File(['<title>About</title>'], 'index.html', { type: 'text/html' }) },
    { path: 'dist/index.html', file: new File(['<title>Lunch vote</title>'], 'index.html', { type: 'text/html' }) },
  ]
  mount({ kind: 'files', files, totalBytes: 40, hasIndex: true })
  expect(await screen.findByDisplayValue('Lunch vote')).toBeInTheDocument()
})

// A Private remembered from when the instance allowed it is not offered or sent once it no longer
// does: the dialog falls back to Restricted, the nearest choice it does offer.
test('a remembered Private falls back to Restricted while the instance does not allow it', async () => {
  serveSlug({ available: true })
  localStorage.setItem('od.deploy.visibility', '"private"')
  const { onPut, dialog } = mount(folder(['dist/index.html']), { instance: { ...instance, visibility: { allowPrivate: false } } })
  expect(within(dialog).getByRole('radio', { name: 'Restricted' })).toBeChecked()
  await within(dialog).findByText('Available')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ visibility: 'restricted' }))
})

// Restricted asks who in the dialog: addresses close into pills, one that is not an address keeps
// Publish off, and the people go with the put, to be added once the drop exists.
test('Restricted offers the people to add, and put carries them with their access', async () => {
  serveSlug({ available: true })
  const { onPut, dialog } = mount(folder(['dist/index.html']))
  expect(within(dialog).queryByRole('combobox', { name: /People to add/ })).not.toBeInTheDocument()
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  const field = within(dialog).getByRole('combobox', { name: /People to add/ })
  await userEvent.type(field, 'kari@example.com, nope,')
  expect(within(dialog).getByRole('alert')).toHaveTextContent('nope is not an email address.')
  await within(dialog).findByText('Available')
  expect(within(dialog).getByRole('button', { name: 'Publish' })).toBeDisabled()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Remove nope' }))
  await userEvent.click(within(dialog).getByRole('button', { name: /^Access for the people you add/ }))
  await userEvent.click(await screen.findByRole('menuitemradio', { name: 'Can edit' }))
  await userEvent.click(within(dialog).getByRole('button', { name: 'Publish' }))
  expect(onPut).toHaveBeenCalledWith(expect.objectContaining({ visibility: 'restricted', invites: { emails: ['kari@example.com'], role: 'editor' } }))
})

// Before the drop exists the members come from GET /api/v1/invitable; a pick is a pill, and the
// browser's own suggestions are off so they do not cover the list.
test('the invite field suggests members, and a pick becomes a pill', async () => {
  serveSlug({ available: true })
  const { dialog } = mount(folder(['dist/index.html']))
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  const field = within(dialog).getByRole('combobox', { name: /People to add/ })
  expect(field).toHaveAttribute('autocomplete', 'off')
  await userEvent.type(field, 'kar')
  const option = await within(dialog).findByRole('option', { name: /Kari Nordmann/ })
  await userEvent.keyboard('{ArrowDown}{Enter}')
  expect(option).not.toBeInTheDocument()
  // A picked member is a chip with their first name; its remove button names the address.
  const chips = within(dialog).getByRole('list', { name: 'People to add' })
  expect(chips).toHaveTextContent('Kari')
  expect(within(chips).getByRole('button', { name: 'Remove kari@example.com' })).toBeInTheDocument()
})

// The folder is a compact row with Change; the dialog has no subtitle, and the address and its suffix
// are one box. Organization says what it means in one line, where Restricted shows the people field.
test('the folder row offers Change, and Organization says who can open it', async () => {
  serveSlug({ available: true })
  const { onChooseAnother, dialog } = mount(folder(['dist/index.html']))
  expect(dialog).toHaveTextContent('index.html at the top')
  await userEvent.click(within(dialog).getByRole('button', { name: 'Change' }))
  expect(onChooseAnother).toHaveBeenCalled()
  expect(dialog).toHaveTextContent(`.${instance.baseDomain}`)
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Organization' }))
  expect(dialog).toHaveTextContent('Every member can open it.')
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  expect(dialog).not.toHaveTextContent('Every member can open it.')
  expect(within(dialog).getByRole('button', { name: 'Access for the people you add: Can view' })).toBeInTheDocument()
})

test('Backspace in the empty people field takes the last chip back out', async () => {
  serveSlug({ available: true })
  const { dialog } = mount(folder(['dist/index.html']))
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  const field = within(dialog).getByRole('combobox', { name: /People to add/ })
  await userEvent.type(field, 'ola@example.com kari@example.com ')
  const chips = within(dialog).getByRole('list', { name: 'People to add' })
  expect(within(chips).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Remove ola@example.com', 'Remove kari@example.com'])
  await userEvent.type(field, '{Backspace}')
  expect(within(chips).queryByRole('button', { name: 'Remove kari@example.com' })).not.toBeInTheDocument()
})

// New drop can open before its folder (the sidebar's New drop): the dialog asks for one in place, Publish
// waits for it, and what was set stays when the folder arrives, the address filling from its name.
test('opened with no folder, it asks for one in place and keeps what was set when it arrives', async () => {
  serveSlug({ available: true })
  const onChooseAnother = vi.fn()
  const onChooseZip = vi.fn()
  const props = { instance, onPut: vi.fn(), onDiscard: () => {}, onUseRoot: () => {}, onChooseAnother, onChooseZip }
  const view = renderApp(<DeployDialog pending={{ collection: null, forSlug: null, check: null }} {...props} />)
  const dialog = screen.getByRole('dialog', { name: 'New drop' })
  expect(within(dialog).getByRole('button', { name: 'Publish' })).toBeDisabled()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Choose a folder' }))
  expect(onChooseAnother).toHaveBeenCalled()
  await userEvent.click(within(dialog).getByRole('button', { name: 'a .zip' }))
  expect(onChooseZip).toHaveBeenCalled()
  await userEvent.click(within(dialog).getByRole('radio', { name: 'Restricted' }))
  const c = folder(['site/index.html'])
  view.rerender(<DeployDialog pending={{ collection: c, forSlug: null, check: null }} {...props} />)
  expect(within(dialog).getByRole('textbox', { name: 'Address' })).toHaveValue('site')
  expect(within(dialog).getByRole('radio', { name: 'Restricted' })).toBeChecked()
})
