import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'
import DeleteSection from './DeleteSection'
import { drop } from '../../test/fixtures'
import { renderApp } from '../../test/render'

afterEach(() => vi.unstubAllGlobals())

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
  renderApp(<DeleteSection drop={drop('demo-sales')} onDeleted={() => {}} />)
  expect(screen.getByText('This drop, all versions, all its saved data and its uploaded assets will be deleted forever.')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Delete…' })).toBeInTheDocument()
})

test('the confirmation is one line and the name in a chip; Delete forever waits for an exact match, with a check', async () => {
  const calls = serve()
  const onDeleted = vi.fn()
  renderApp(<DeleteSection drop={drop('demo-sales')} onDeleted={onDeleted} />)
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

test('Esc and Keep it go back to the resting box with the focus on Delete…', async () => {
  serve()
  renderApp(<DeleteSection drop={drop('demo-sales')} onDeleted={() => {}} />)
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  await userEvent.keyboard('demo{Escape}')
  await waitFor(() => expect(screen.getByRole('button', { name: 'Delete…' })).toHaveFocus())
  await userEvent.click(screen.getByRole('button', { name: 'Delete…' }))
  expect(screen.getByRole('textbox', { name: 'Type demo-sales to confirm' })).toHaveValue('')
  await userEvent.click(screen.getByRole('button', { name: 'Keep it' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Delete…' })).toHaveFocus())
})

// Delete… in a drop's menu arrives here with the question already asked, at the field for the name.
test('arriving from Delete… (asked) opens the confirmation with the field focused', () => {
  serve()
  renderApp(<DeleteSection drop={drop('demo-sales')} onDeleted={() => {}} asked />)
  const form = screen.getByRole('form', { name: 'Confirm deleting demo-sales' })
  expect(within(form).getByRole('textbox', { name: 'Type demo-sales to confirm' })).toHaveFocus()
  expect(screen.queryByRole('button', { name: 'Delete…' })).not.toBeInTheDocument()
})
