import { fireEvent, render, screen } from '@testing-library/react'
import { expect, test, vi } from 'vitest'

vi.mock('../lib/collect', async (orig) => {
  const mod = await orig<typeof import('../lib/collect')>()
  return { ...mod, collectFromDataTransfer: vi.fn(async () => ({ kind: 'files', files: [], totalBytes: 0, hasIndex: true })) }
})

import { FolderDropProvider } from './FolderDropProvider'
import { useFolderDrop } from '../hooks/useFolderDrop'
import { collectFromDataTransfer, type Collection } from '../lib/collect'

function Probe() {
  const { dragging, over, bind } = useFolderDrop()
  return (
    <div>
      <p>{`dragging:${dragging} over:${over ?? 'none'}`}</p>
      <div data-testid="card" {...bind('lunch')}>
        card
      </div>
    </div>
  )
}

const files = { types: ['Files'], items: [], files: [] }
const text = { types: ['text/plain'], items: [], files: [] }

test('a drag that carries files tints the page, and one that carries text does not', () => {
  render(
    <FolderDropProvider enabled onDrop={() => {}}>
      <Probe />
    </FolderDropProvider>,
  )
  fireEvent.dragEnter(document.body, { dataTransfer: text })
  expect(screen.getByText('dragging:false over:none')).toBeInTheDocument()
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  expect(screen.getByText('dragging:true over:none')).toBeInTheDocument()
  fireEvent.dragLeave(document.body, { dataTransfer: files })
  expect(screen.getByText('dragging:false over:none')).toBeInTheDocument()
})

test('a drop on a bound card reports its slug, elsewhere null, and the default is prevented', async () => {
  const onDrop = vi.fn()
  render(
    <FolderDropProvider enabled onDrop={onDrop}>
      <Probe />
    </FolderDropProvider>,
  )
  const card = screen.getByTestId('card')
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  fireEvent.dragEnter(card, { dataTransfer: files })
  expect(screen.getByText('dragging:true over:lunch')).toBeInTheDocument()
  fireEvent.drop(card, { dataTransfer: files })
  await vi.waitFor(() => expect(onDrop).toHaveBeenLastCalledWith(expect.objectContaining({ kind: 'files' }), 'lunch'))
  expect(screen.getByText('dragging:false over:none')).toBeInTheDocument()
  const elsewhere = new Event('drop', { bubbles: true, cancelable: true }) as DragEvent
  Object.defineProperty(elsewhere, 'dataTransfer', { value: files })
  document.body.dispatchEvent(elsewhere)
  expect(elsewhere.defaultPrevented).toBe(true)
  await vi.waitFor(() => expect(onDrop).toHaveBeenLastCalledWith(expect.objectContaining({ kind: 'files' }), null))
})

test('disabled, a file drop is still prevented but never offered', async () => {
  const onDrop = vi.fn()
  render(
    <FolderDropProvider enabled={false} onDrop={onDrop}>
      <Probe />
    </FolderDropProvider>,
  )
  fireEvent.dragEnter(document.body, { dataTransfer: files })
  expect(screen.getByText('dragging:false over:none')).toBeInTheDocument()
  const drop = new Event('drop', { bubbles: true, cancelable: true }) as DragEvent
  Object.defineProperty(drop, 'dataTransfer', { value: files })
  document.body.dispatchEvent(drop)
  expect(drop.defaultPrevented).toBe(true)
  await new Promise((r) => setTimeout(r, 0))
  expect(onDrop).not.toHaveBeenCalled()
})

test('a folder dropped on a card cannot fill a different version dialog opened during the walk', async () => {
  const onDrop = vi.fn()
  let finish!: (files: Collection) => void
  const walk = new Promise<Collection>((resolve) => { finish = resolve })
  vi.mocked(collectFromDataTransfer).mockReturnValueOnce(walk)
  const view = render(<FolderDropProvider enabled onDrop={onDrop}><Probe /></FolderDropProvider>)
  fireEvent.drop(screen.getByTestId('card'), { dataTransfer: files })
  view.rerender(
    <FolderDropProvider enabled pending={{ forSlug: 'report', collection: null, check: null }} onDrop={onDrop}>
      <Probe />
    </FolderDropProvider>,
  )
  finish({ kind: 'files', files: [], totalBytes: 0, hasIndex: true })
  await walk
  expect(onDrop).not.toHaveBeenCalled()
})
