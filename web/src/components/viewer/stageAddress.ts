import type { Drop, Version } from '../../api/types'

/** stageUrl is the address the stage shows: a version's preview, a page of the live drop, or the drop's own. */
export function stageUrl(drop: Drop, preview: Version | null, at?: { path: string }): string {
  if (preview?.previewUrl) return preview.previewUrl
  // Treat a stored pin's path as a path even if it starts with two slashes.
  return at?.path.startsWith('/') ? new URL('.' + at.path, new URL(drop.url).origin).href : drop.url
}

/**
 * framable says whether the stage has a website to frame: a preview with an address of its own, or
 * with no preview something published. A draft can be previewed before anything is published.
 */
export function framable(drop: Drop, preview: Version | null): boolean {
  return preview ? !!preview.previewUrl : drop.currentDeploy !== null
}
