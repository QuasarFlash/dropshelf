import { createContext, useContext } from 'react'
import type { Role, Visibility } from '../api/types'
import type { CardState } from '../components/drops/state'
import type { Check } from '../lib/checks'
import type { Collection } from '../lib/collect'
import type { Phase } from './useDeployFlow'

/**
 * Pending is what the deploy dialog shows: the collection, who it is a new version of, and the check
 * that stops it. The collection is null until files are chosen. A retry restores the note.
 */
export type Pending = { collection: Collection | null; forSlug: string | null; check: Check | null; initialNote?: string }

/**
 * PutRequest is what the deploy dialog asks for. name and description are undefined when the field
 * was never touched and empty, so the server takes the page's; "" is a person's "none".
 */
export type PutRequest =
  | { forSlug: string; note?: string }
  | {
      slug: string
      retention: string
      visibility: Visibility
      name?: string
      description?: string
      note?: string
      /** With publish false, the first version waits as a draft. */
      publish?: boolean
      invites?: { emails: string[]; role: Role }
    }

export type DeployApi = {
  phase: Phase
  /** current is the run on screen: the slug it is for (null when the name was left to the server) and the drop it is a new version of. */
  current: { slug: string | null; forSlug: string | null; folder: string } | null
  pending: Pending | null
  /** asked is the name the last attempt asked for, which Try again puts back in the field. */
  asked: string
  /** base is the live version the page shows for that drop, what a new version is built on. */
  newVersion: (forSlug: string, base?: string) => void
  /** newDrop opens the New drop dialog before any folder, so its settings can be seen and set first. */
  newDrop: () => void
  chooseZip: () => void
  offer: (c: Collection, forSlug: string | null, base?: string) => void
  applyRoot: () => void
  discard: () => void
  put: (req: PutRequest) => void
  tryAgain: () => void
  startOver: () => void
  recheck: () => Promise<void>
  resume: () => Promise<void>
  cancel: () => void
  canCancel: boolean
  /** stateOf is the badge a drop's card wears; null is the upload whose name the server picks. */
  stateOf: (slug: string | null) => CardState | undefined
  /** showOutcome opens the outcome dialog for the failed, unconfirmed or unwatched upload. */
  showOutcome: () => void
}

export const DeployContext = createContext<DeployApi | null>(null)

const inert: DeployApi = {
  phase: { name: 'idle' },
  current: null,
  pending: null,
  asked: '',
  newVersion: () => {},
  newDrop: () => {},
  chooseZip: () => {},
  offer: () => {},
  applyRoot: () => {},
  discard: () => {},
  put: () => {},
  tryAgain: () => {},
  startOver: () => {},
  recheck: async () => {},
  resume: async () => {},
  cancel: () => {},
  canCancel: false,
  stateOf: () => undefined,
  showOutcome: () => {},
}

/** useDeploy is how the bar, the cards, the dialog and the viewer reach the one upload. Outside a provider it is inert. */
export function useDeploy(): DeployApi {
  return useContext(DeployContext) ?? inert
}
