import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import { DropActions } from './Settings'
import { drop } from '../../test/fixtures'
import { renderApp } from '../../test/render'

afterEach(() => vi.unstubAllGlobals())

test('inline archive keeps the reviewed revision and displays the deadline and any error in place', async () => {
  const fetcher = vi.fn(async () => Response.json({ title: 'Drop changed', detail: 'Refresh and try again.' }, { status: 409 }))
  vi.stubGlobal('fetch', fetcher)
  const actions = (archiveRevision: string) => (
    <DropActions drop={drop('draft', { archiveRevision, currentDeploy: null, archiveMaxAgeDays: 30 })} onDeleted={() => {}} />
  )
  const { rerender } = renderApp(actions('before'))
  await userEvent.click(screen.getByRole('button', { name: 'Archive' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  const prompt = screen.getByRole('group', { name: 'Confirm archiving draft' })
  expect(prompt).toHaveTextContent('This draft will move to Archived.')
  expect(prompt).toHaveTextContent('Restore within 30 days')
  rerender(actions('after'))
  await userEvent.click(within(prompt).getByRole('button', { name: 'Archive' }))
  expect(await within(prompt).findByRole('alert')).toHaveTextContent('Refresh and try again.')
  expect(fetcher).toHaveBeenCalledWith('/api/v1/drops/draft/archive', expect.objectContaining({ body: '{"revision":"before"}' }))
  await userEvent.click(within(prompt).getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Archive' })).toHaveFocus())
  expect(screen.getByRole('button', { name: 'Delete…' })).toBeEnabled()
})

function serve() {
  const calls: { method: string; url: string }[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ method: init?.method ?? 'GET', url: String(input).replace(/^https?:\/\/[^/]+/, '') })
    return new Response(null, { status: 204 })
  }))
  return calls
}

test('at rest the box says what goes, with Delete… at its right', () => {
  serve()
  renderApp(<DropActions drop={drop('demo-sales')} onDeleted={() => {}} />)
  expect(screen.getByText('This drop, all versions, all its saved data and its uploaded assets will be deleted forever.')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Delete…' })).toBeInTheDocument()
})

test('the confirmation is one line and the name in a chip; Delete forever waits for an exact match, with a check', async () => {
  const calls = serve()
  const onDeleted = vi.fn()
  renderApp(<DropActions drop={drop('demo-sales')} onDeleted={onDeleted} />)
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  const form = screen.getByRole('form', { name: 'Confirm deleting demo-sales' })
  expect(within(form).getByText('This cannot be undone.')).toBeInTheDocument()
  expect(within(form).getByText('demo-sales', { selector: 'code' })).toBeInTheDocument()
  expect(form.querySelector('ul')).toBeNull()
  const field = within(form).getByRole('textbox', { name: 'Type demo-sales to confirm' })
  // The label is regular text; only the name in its chip stands out.
  expect(form.querySelector('label')).not.toHaveClass('font-medium')
  expect(form.querySelector('label')).toHaveClass('font-normal')
  expect(field).toHaveFocus()
  const go = within(form).getByRole('button', { name: 'Delete forever' })
  await userEvent.type(field, 'demo-sale')
  expect(go).toBeDisabled()
  expect(form.querySelector('.text-success')).toBeNull()
  await userEvent.type(field, 's')
  expect(go).toBeEnabled()
  expect(form.querySelector('.text-success')).not.toBeNull()
  await userEvent.click(go)
  await waitFor(() => expect(calls).toContainEqual({ method: 'DELETE', url: '/api/v1/drops/demo-sales' }))
})

test('Esc and Cancel go back to the resting box with the focus on Delete…', async () => {
  serve()
  renderApp(<DropActions drop={drop('demo-sales')} onDeleted={() => {}} />)
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  await userEvent.keyboard('demo{Escape}')
  await waitFor(() => expect(screen.getByRole('button', { name: 'Delete…' })).toHaveFocus())
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  expect(screen.getByRole('textbox', { name: 'Type demo-sales to confirm' })).toHaveValue('')
  await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Delete…' })).toHaveFocus())
})

// Delete… in a drop's menu arrives here with the question already asked, at the field for the name.
test('arriving from Delete… (asked) opens the confirmation with the field focused', () => {
  serve()
  renderApp(<DropActions drop={drop('demo-sales')} onDeleted={() => {}} asked />)
  const form = screen.getByRole('form', { name: 'Confirm deleting demo-sales' })
  expect(within(form).getByRole('textbox', { name: 'Type demo-sales to confirm' })).toHaveFocus()
  expect(screen.queryByRole('button', { name: 'Delete…' })).not.toBeInTheDocument()
})
