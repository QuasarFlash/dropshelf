import type { Instance } from '../api/types'
import { strippedRoot, summarize, type Collection } from './collect'
import { formatBytes, formatCount, formatLimit } from './format'

/**
 * Check is the one thing that stops a collection going online, with one way forward: the design's
 * drop zone shows it in the folder row the moment a folder lands, before the dialog asks for a name.
 * `use-root` is offered when the index sits one folder down and the fix is to use that folder;
 * everything else asks for another folder.
 */
export type Check = { message: string; action: { label: string; kind: 'use-root' | 'choose-another' } }

const chooseAnother = { label: 'Choose another folder', kind: 'choose-another' } as const

/** folderName is what the reader dropped, in their words: the folder, the zip without its suffix, or "the folder". */
export function folderName(c: Collection): string {
  if (c.kind === 'zip') return c.file.name.replace(/\.zip$/i, '')
  return strippedRoot(c.files.map((f) => f.path)) || 'the folder'
}

/**
 * indexRoot finds the one first-level folder (after the common root) that holds an index.html, so
 * the check can say "It is in portfolio/dist" and offer to use it. "" when there is no such folder,
 * or more than one.
 */
function indexRoot(c: Extract<Collection, { kind: 'files' }>): string {
  const root = strippedRoot(c.files.map((f) => f.path))
  const prefix = root ? `${root}/` : ''
  const found = new Set<string>()
  for (const f of c.files) {
    const rest = f.path.startsWith(prefix) ? f.path.slice(prefix.length) : f.path
    const m = /^([^/]+)\/index\.html$/.exec(rest)
    if (m) found.add(m[1])
  }
  return found.size === 1 ? [...found][0] : ''
}

/**
 * checkCollection is the client-side echo of the server's refusals, so nobody spends a minute
 * zipping and uploading what the server was always going to refuse. The server stays the authority
 * and answers with a problem document either way. A zip is checked against maxZipBytes alone, because
 * what is inside it is unknown until the server opens it; a folder is checked against the unpacked
 * limits, because the zip this dashboard builds is never larger than its contents.
 */
export function checkCollection(c: Collection, limits: Instance['limits']): Check | null {
  const name = folderName(c)
  if (c.kind === 'zip') {
    const zipAction = { label: 'Choose another zip', kind: 'choose-another' } as const
    if (c.file.size === 0) return { message: `${c.file.name} is empty, so there is nothing to put online.`, action: zipAction }
    if (c.file.size > limits.maxZipBytes) {
      return { message: `${c.file.name} is ${formatBytes(c.file.size)}. The limit is ${formatLimit(limits.maxZipBytes)} zipped.`, action: zipAction }
    }
    return null
  }
  if (c.files.length === 0) {
    return {
      message: `There is nothing in ${name} to put online: it is empty, or holds only files dropshelf leaves out, such as .DS_Store, .git and node_modules.`,
      action: chooseAnother,
    }
  }
  if (c.files.length === 1 && !c.files[0].path.includes('/') && c.files[0].path !== 'index.html') {
    return { message: 'That is a file. Drop a folder, or a zip of one.', action: chooseAnother }
  }
  if (!c.hasIndex) {
    const inner = indexRoot(c)
    if (inner) {
      const root = strippedRoot(c.files.map((f) => f.path))
      return { message: `No index.html at the top of ${name}. It is in ${root ? `${root}/` : ''}${inner}.`, action: { label: `Use ${inner}`, kind: 'use-root' } }
    }
    return { message: `No index.html at the top of ${name}. Choose the folder your tool builds, usually dist, build or out.`, action: chooseAnother }
  }
  if (c.files.length > limits.maxFiles) {
    return { message: `${name} has ${formatCount(c.files.length, 'file')}. The limit is ${formatCount(limits.maxFiles, 'file')}.`, action: chooseAnother }
  }
  if (c.totalBytes > limits.maxTotalBytes) {
    return { message: `${name} is ${formatBytes(c.totalBytes)}. The limit is ${formatLimit(limits.maxTotalBytes)} unpacked.`, action: chooseAnother }
  }
  const big = c.files.find((f) => f.file.size > limits.maxFileBytes)
  if (big) return { message: `${big.path} is ${formatBytes(big.file.size)}. The limit is ${formatLimit(limits.maxFileBytes)} per file.`, action: chooseAnother }
  return null
}

/**
 * suggestedName is the name the dialog prefills: the folder's name as a slug. Anything outside
 * a-z, 0-9 becomes one hyphen, the ends are trimmed, and the result is cut to the slug's 53. A name
 * nothing survives of is empty, which asks the server to pick one, and is better than a name the
 * server would refuse on sight.
 */
export function suggestedName(c: Collection): string {
  const name = folderName(c)
  if (name === 'the folder') return ''
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 53)
    .replace(/-+$/, '')
}

/**
 * narrowToRoot narrows a folder to the one first-level folder under its common root that the check named,
 * which is what "Use dist" does. The outer root comes off every path, so the result is exactly the
 * collection a drop of that inner folder would have produced: `dist/index.html`, whose one common
 * root the server strips, and the index serves at the top.
 */
export function narrowToRoot(c: Collection, inner: string): Collection {
  if (c.kind !== 'files') return c
  const root = strippedRoot(c.files.map((f) => f.path))
  const outer = root ? `${root}/` : ''
  const prefix = `${outer}${inner}/`
  return summarize(c.files.filter((f) => f.path.startsWith(prefix)).map((f) => ({ ...f, path: f.path.slice(outer.length) })))
}
