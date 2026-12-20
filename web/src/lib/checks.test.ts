import { expect, test } from 'vitest'
import type { Instance } from '../api/types'
import type { Collection } from './collect'
import { strippedRoot } from './collect'
import { checkCollection, folderName, suggestedName, narrowToRoot } from './checks'

const limits: Instance['limits'] = { maxZipBytes: 100 * 2 ** 20, maxFiles: 5000, maxFileBytes: 25 * 2 ** 20, maxTotalBytes: 500 * 2 ** 20, maxDropsPerUser: 100, maxLiveBytesPerUser: 0 }

function folder(paths: string[], size: number | ((path: string) => number) = 10): Collection {
  const sizeOf = typeof size === 'number' ? () => size : size
  const files = paths.map((path) => ({ path, file: new File([new Uint8Array(sizeOf(path))], path.split('/').pop() ?? path) }))
  // hasIndex as collect.ts computes it: index.html at the top once the common root is stripped.
  const root = strippedRoot(paths)
  const index = root ? `${root}/index.html` : 'index.html'
  return { kind: 'files', files, totalBytes: files.reduce((n, f) => n + f.file.size, 0), hasIndex: paths.includes(index) }
}

function zip(name: string, size: number): Collection {
  return { kind: 'zip', file: new File([new Uint8Array(size)], name, { type: 'application/zip' }) }
}

test('a folder with index.html one level down offers Use dist', () => {
  const c = folder(['portfolio/dist/index.html', 'portfolio/dist/a.css'])
  expect(checkCollection(c, limits)).toEqual({
    message: 'No index.html at the top of portfolio. It is in portfolio/dist.',
    action: { label: 'Use dist', kind: 'use-root' },
  })
})

test('a folder with no index anywhere says what to choose', () => {
  const c = folder(['portfolio/a.css', 'portfolio/js/app.js'])
  expect(checkCollection(c, limits)).toEqual({
    message: 'No index.html at the top of portfolio. Choose the folder your tool builds, usually dist, build or out.',
    action: { label: 'Choose another folder', kind: 'choose-another' },
  })
})

test('a single file that is not a zip is a file', () => {
  expect(checkCollection(folder(['readme.txt']), limits)?.message).toBe('That is a file. Drop a folder, or a zip of one.')
})

test('a single index.html is a website', () => {
  expect(checkCollection(folder(['index.html']), limits)).toBeNull()
  expect(checkCollection(folder(['portfolio/index.html', 'portfolio/a.css']), limits)).toBeNull()
})

test('size, count and per-file limits name the numbers', () => {
  expect(checkCollection(zip('site.zip', 212 * 2 ** 20), limits)?.message).toBe('site.zip is 222.3 MB. The limit is 100 MB zipped.')
  expect(checkCollection(zip('site.zip', 0), limits)?.action.label).toBe('Choose another zip')
  expect(checkCollection(zip('site.zip', 0), limits)?.message).toBe('site.zip is empty, so there is nothing to put online.')
  const many = folder(Array.from({ length: 5001 }, (_, i) => `portfolio/f${i}.txt`).concat('portfolio/index.html'), 1)
  expect(checkCollection(many, limits)?.message).toBe('portfolio has 5,002 files. The limit is 5,000 files.')
  const big = folder(['portfolio/index.html', 'portfolio/big.mp4'], (p) => (p.endsWith('.mp4') ? 30 * 2 ** 20 : 10))
  const tight = { ...limits, maxTotalBytes: 20 * 2 ** 20 }
  expect(checkCollection(big, tight)?.message).toBe('portfolio is 31.5 MB. The limit is 20 MB unpacked.')
  const wide = { ...limits, maxTotalBytes: 2 ** 30 }
  expect(checkCollection(big, wide)?.message).toBe('portfolio/big.mp4 is 31.5 MB. The limit is 25 MB per file.')
  expect(checkCollection(big, wide)?.action).toEqual({ label: 'Choose another folder', kind: 'choose-another' })
})

test('an empty collection says so', () => {
  expect(checkCollection({ kind: 'files', files: [], totalBytes: 0, hasIndex: false }, limits)?.message).toBe(
    'There is nothing in the folder to put online: it is empty, or holds only files dropshelf leaves out, such as .DS_Store, .git and node_modules.',
  )
})

test('folderName is the common root, the zip name, or the folder', () => {
  expect(folderName(folder(['My Site/index.html', 'My Site/a.css']))).toBe('My Site')
  expect(folderName(zip('Q3 report.zip', 1))).toBe('Q3 report')
  expect(folderName(folder(['index.html', 'a.css']))).toBe('the folder')
})

test('suggestedName slugifies the folder and gives up cleanly', () => {
  expect(suggestedName(folder(['My Site (final)/index.html']))).toBe('my-site-final')
  expect(suggestedName(folder(['Rapport 2026/index.html']))).toBe('rapport-2026')
  expect(suggestedName(folder(['dist/index.html']))).toBe('dist')
  expect(suggestedName(folder(['Æøå/index.html']))).toBe('')
  expect(suggestedName(zip('Q3 report.zip', 1))).toBe('q3-report')
  expect(suggestedName(folder(['index.html', 'a.css']))).toBe('')
  expect(suggestedName(folder([`${'a'.repeat(60)}/index.html`])).length).toBe(53)
})

test('narrowToRoot keeps only the files under the root and finds the index', () => {
  const c = folder(['portfolio/dist/index.html', 'portfolio/dist/a.css', 'portfolio/src/x.ts'])
  const r = narrowToRoot(c, 'dist')
  expect(r.kind).toBe('files')
  if (r.kind !== 'files') return
  // Re-rooted to the inner folder, which is what dropping that folder itself would have produced.
  expect(r.files.map((f) => f.path)).toEqual(['dist/index.html', 'dist/a.css'])
  expect(r.hasIndex).toBe(true)
  expect(r.totalBytes).toBe(20)
  expect(checkCollection(r, limits)).toBeNull()
})
