import type { Anchor } from '../../api/types'

export type Spot = Omit<Anchor, 'additional'>
export type Placement = Pick<Spot, 'selector' | 'tag' | 'text' | 'point'>

/** Only placement data may reach the page, including for each member of a group. */
export function placement({ selector, tag, text, point }: Placement): Placement {
  return { selector, tag, text, ...(point ? { point: { x: point.x, y: point.y } } : {}) }
}

export const MAX_SPOTS = 8

export function spotsOf({ additional = [], ...first }: Anchor): Spot[] {
  return [first, ...additional]
}

/** The single-spot format stays the same, even after editing a group down to one. */
export function anchorOf([first, ...additional]: Spot[]): Anchor {
  return additional.length ? { ...first, additional } : first
}

export type Selection = { spots: Spot[]; undo: Spot[][] }

export function toggleSpot(selection: Selection, spot: Spot): Selection {
  const { spots, undo } = selection
  const present = spots.some((s) => s.selector === spot.selector)
  if (!present && spots.length >= MAX_SPOTS) return selection
  return {
    spots: present ? spots.filter((s) => s.selector !== spot.selector) : [...spots, spot],
    // A frame can send arbitrarily many picks. Keep a bounded history.
    undo: [...undo.slice(-31), spots],
  }
}
