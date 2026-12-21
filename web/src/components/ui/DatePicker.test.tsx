import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { vi } from 'vitest'
import DatePicker from './DatePicker'
import Dialog from './Dialog'

// The calendar adds "Today, " to the current day's accessible name.
beforeEach(() => {
  vi.setSystemTime(new Date(2026, 11, 17, 12))
})
afterEach(() => vi.useRealTimers())

function Harness({ onChange = () => {}, max = '2027-01-10' }: { onChange?: (iso: string) => void; max?: string }) {
  const [day, setDay] = useState('2026-12-17')
  return (
    <DatePicker
      label="Last day online"
      value={day}
      min="2026-12-02"
      max={max}
      onChange={(iso) => {
        setDay(iso)
        onChange(iso)
      }}
    />
  )
}

const trigger = () => screen.getByRole('button', { name: /^Last day online/ })

test('the field shows the day in words, and its name says what it is set to', () => {
  render(<Harness />)
  expect(trigger()).toHaveAccessibleName('Last day online: Thu 17 Dec 2026')
  expect(trigger()).toHaveTextContent('Thu 17 Dec 2026')
})

test('it opens the app’s own calendar on the chosen day, and a click picks a day and closes it', async () => {
  const picked = vi.fn()
  render(<Harness onChange={picked} />)
  await userEvent.click(trigger())
  expect(screen.getByRole('grid', { name: 'December 2026' })).toBeInTheDocument()
  // Weeks start on Monday. The weekday row is hidden from screen readers: each day names its own.
  expect(document.querySelector('thead th')).toHaveAttribute('aria-label', 'Monday')
  await waitFor(() => expect(screen.getByRole('button', { name: /17 December 2026, selected/ })).toHaveFocus())
  await userEvent.click(screen.getByRole('button', { name: /^Tuesday, 22 December 2026/ }))
  expect(picked).toHaveBeenCalledWith('2026-12-22')
  await waitFor(() => expect(screen.queryByRole('grid')).not.toBeInTheDocument())
  expect(trigger()).toHaveAccessibleName('Last day online: Tue 22 Dec 2026')
})

test('days outside min and max cannot be picked', async () => {
  const picked = vi.fn()
  render(<Harness onChange={picked} />)
  await userEvent.click(trigger())
  expect(screen.getByRole('button', { name: /^Tuesday, 1 December 2026/ })).toBeDisabled()
  expect(screen.getByRole('button', { name: /^Wednesday, 2 December 2026/ })).toBeEnabled()
  await userEvent.click(screen.getByRole('button', { name: 'Go to the Next Month' }))
  expect(screen.getByRole('button', { name: /^Sunday, 10 January 2027/ })).toBeEnabled()
  expect(screen.getByRole('button', { name: /^Monday, 11 January 2027/ })).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: /^Monday, 11 January 2027/ }))
  expect(picked).not.toHaveBeenCalled()
})

test('the arrow keys move by day, Page Down by month, and Enter picks', async () => {
  const picked = vi.fn()
  render(<Harness onChange={picked} max="2027-03-01" />)
  await userEvent.click(trigger())
  await waitFor(() => expect(screen.getByRole('button', { name: /17 December 2026/ })).toHaveFocus())
  await userEvent.keyboard('{ArrowRight}')
  expect(screen.getByRole('button', { name: /^Friday, 18 December 2026/ })).toHaveFocus()
  await userEvent.keyboard('{PageDown}')
  expect(screen.getByRole('grid', { name: 'January 2027' })).toBeInTheDocument()
  await userEvent.keyboard('{PageUp}{Enter}')
  expect(picked).toHaveBeenCalledWith('2026-12-18')
})

test('Esc closes it unchanged and gives the focus back to the field', async () => {
  const picked = vi.fn()
  render(<Harness onChange={picked} />)
  await userEvent.click(trigger())
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('grid')).not.toBeInTheDocument())
  expect(trigger()).toHaveFocus()
  expect(picked).not.toHaveBeenCalled()
})

// A dialog traps the focus, so a calendar outside it would have the focus pulled back and close at
// once: inside a dialog the calendar is put in the dialog's own element, and a day can be picked.
test('inside a dialog the calendar stays open and a day can be picked', async () => {
  const picked = vi.fn()
  render(
    <Dialog open onOpenChange={() => {}} title="New drop">
      <Harness onChange={picked} />
    </Dialog>,
  )
  await userEvent.click(trigger())
  const grid = await screen.findByRole('grid', { name: 'December 2026' })
  expect(screen.getByRole('dialog', { name: 'New drop' })).toContainElement(grid)
  await userEvent.click(screen.getByRole('button', { name: /^Monday, 21 December 2026/ }))
  expect(picked).toHaveBeenCalledWith('2026-12-21')
})
