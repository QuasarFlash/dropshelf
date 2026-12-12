import { expect, test } from 'vitest'

// Values the stylesheet names as tokens are used by name. This guard reads every source file and
// fails on one written out by hand.
const sources = import.meta.glob(['../**/*.{ts,tsx}', '!../**/*.test.{ts,tsx}'], { query: '?raw', import: 'default', eager: true }) as Record<string, string>

// Code lines only; a comment may name a value to explain it.
function code(src: string): string {
  return src
    .split('\n')
    .filter((line) => !/^\s*(\*|\/\/|\/\*)/.test(line))
    .join('\n')
}

function filesWith(pattern: RegExp, except: string[] = []): string[] {
  return Object.entries(sources)
    .filter(([file, src]) => !except.includes(file) && pattern.test(code(src)))
    .map(([file]) => file)
}

test('the sources are found', () => {
  expect(Object.keys(sources).length).toBeGreaterThan(100)
})

// The pin layer hands the curve to a script animation, which cannot read a class.
test('the easing is ease-v2, not the curve written out', () => {
  expect(filesWith(/cubic-bezier\(\.2,\s*\.8,\s*\.2,\s*1\)/, ['../components/viewer/PinLayer.tsx'])).toEqual([])
})

test('a scrim is bg-scrim, not a colour of its own', () => {
  expect(filesWith(/#090D14|bg-slate-900\//i)).toEqual([])
})

test('the accent tints are their tokens, not a mix written out', () => {
  expect(filesWith(/color-mix\(in_srgb,var\(--accent\)_18%/)).toEqual([])
})

test('no radius beyond the scale and no type between its steps', () => {
  expect(filesWith(/rounded(-[a-z]{1,2})?-[23]?xl\b|text-\[11\.5px\]/)).toEqual([])
})
