import { screen } from '@testing-library/react'
import { expect, test } from 'vitest'
import { drop as makeDrop } from '../../test/fixtures'
import { renderApp } from '../../test/render'
import Stage from './Stage'
import { stageUrl } from './stageAddress'

const pin = { picking: false, canPin: true, why: null, onToggle: () => {} }
const live = { id: 'D3', version: 3, status: 'live' as const, fileCount: 3, totalBytes: 1500, source: 'web' as const, createdAt: '2026-09-14T10:00:00Z' }

test('a saved pin can only move the viewer to another path on this drop', () => {
  const drop = makeDrop('lunch')
  for (const path of ['//other.example.com', '/\\other.example.com', '//[']) {
    expect(new URL(stageUrl(drop, null, { path })).origin).toBe(new URL(drop.url).origin)
  }
  expect(stageUrl(drop, null, { path: '/sales#/chart' })).toBe('https://lunch.drop.example.com/sales#/chart')
})

test('the layer is drawn over the stage, after the frame in the document, and lets presses through', () => {
  const r = renderApp(<Stage drop={{ ...makeDrop('lunch'), currentDeploy: live }} width="desktop" onWidth={() => {}} preview={null} onBackToLive={() => {}} pin={pin} layer={<p>Beside a pin</p>} />)
  const layer = r.container.querySelector('[data-stage-layer]')!
  expect(layer).toContainElement(screen.getByText('Beside a pin'))
  expect(layer).toHaveClass('pointer-events-none', 'absolute', 'inset-0')
  const frame = screen.getByTitle('lunch website')
  expect(frame.compareDocumentPosition(layer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  // It is the stage's own layer, beside the frame's scrolling container, not inside it.
  expect(layer.contains(frame)).toBe(false)
  expect(layer.parentElement).toHaveClass('relative')
})

test('a drop with no website has no layer', () => {
  const r = renderApp(<Stage drop={{ ...makeDrop('lunch'), currentDeploy: null }} width="desktop" onWidth={() => {}} preview={null} onBackToLive={() => {}} pin={pin} layer={<p>Beside a pin</p>} />)
  expect(r.container.querySelector('[data-stage-layer]')).toBeNull()
})

test('the toolbar stays above the layer, so nothing drawn beside a pin covers it', () => {
  const r = renderApp(<Stage drop={{ ...makeDrop('lunch'), currentDeploy: live }} width="desktop" onWidth={() => {}} preview={null} onBackToLive={() => {}} pin={pin} layer={<p>Beside a pin</p>} />)
  const bar = screen.getByRole('toolbar', { name: 'Drop tools' }).parentElement!
  expect(bar).toHaveClass('z-20')
  expect(r.container.querySelector('[data-stage-layer]')).toHaveClass('z-10')
})
