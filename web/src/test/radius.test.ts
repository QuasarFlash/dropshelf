import { expect, test } from 'vitest'

// The radius scale (design-system.html, Size, radius, space): sm and inner 6px for things inside things, md 8px for every control, card and lg
// 12px for cards, panels, menus and dialogs, and full for pills. This guard keeps the classes on
// those named steps.
const sources = import.meta.glob(['../**/*.{ts,tsx}', '!../**/*.test.{ts,tsx}'], { query: '?raw', import: 'default', eager: true }) as Record<string, string>

// The only places rounded-lg belongs: the windows that sit over the page.
const LG = ['../components/ui/Dialog.tsx', '../components/ui/Overlay.tsx', '../components/viewer/Viewer.tsx']
// Literal radii with a reason: the pin's teardrop, and a link's stretched box taking its card's corners.
const LITERALS = new Set(['rounded-[4px_13px_13px_13px]', 'rounded-[inherit]'])

// Class names on code lines; prose in comments ("rounded down") is not a class.
function classes(src: string): string[] {
  return src
    .split('\n')
    .filter((line) => !/^\s*(\*|\/\/|\/\*)/.test(line))
    .flatMap((line) => line.match(/(?<=[\s'"`:])rounded(?:-[\w[\]_.%-]+)?(?=[\s'"`])/g) ?? [])
}

test('the sources are found', () => {
  expect(Object.keys(sources).length).toBeGreaterThan(100)
})

test('every radius is a named step of the scale', () => {
  const off: string[] = []
  for (const [file, src] of Object.entries(sources)) {
    for (const c of classes(src)) {
      if (c === 'rounded') off.push(`${file}: bare rounded, name the step`)
      else if (c.startsWith('rounded-[') && !LITERALS.has(c)) off.push(`${file}: ${c}`)
    }
  }
  expect(off).toEqual([])
})

test('rounded-lg stays on dialogs, overlays and the viewer window', () => {
  const off = Object.entries(sources)
    .filter(([file, src]) => !LG.includes(file) && classes(src).includes('rounded-lg'))
    .map(([file]) => file)
  expect(off).toEqual([])
})
