import { createElement, useMemo, type CSSProperties } from 'react'
import { H, pictureOf, W, type PictureShape } from '../../lib/picture'
import { cn } from './cn'

type Vars = CSSProperties & Record<`--${string}`, string>

// DRIFT moves a shape by its own --dx, --dy and --rot while the enclosing card is hovered or focused.
const DRIFT =
  'transition-transform duration-[320ms] ease-v2 group-hover/card:[transform:translate(var(--dx),var(--dy))_rotate(var(--rot))] group-has-[:focus-visible]/card:[transform:translate(var(--dx),var(--dy))_rotate(var(--rot))] motion-reduce:transition-none motion-reduce:group-hover/card:[transform:none] motion-reduce:group-has-[:focus-visible]/card:[transform:none]'

// paintOf turns a palette slot into the shape's paint: a soft fill, or a thin line that keeps its
// width at every size the picture is drawn at.
function paintOf(s: PictureShape) {
  if ('fill' in s.paint) return { style: { fill: `var(--gp${s.paint.fill})` } }
  return { fill: 'none', style: { stroke: `var(--gp${s.paint.stroke})` }, strokeWidth: 1.25, vectorEffect: 'non-scaling-stroke', strokeLinejoin: 'round' as const, strokeLinecap: 'round' as const }
}

/**
 * DropPicture is a drop's picture (design-system.md, Drop pictures): drawn from its address, in the
 * system's colours at a soft strength, on whatever surface it sits on. Both themes' colours ride on
 * CSS variables, so a theme switch needs no redraw; index.css picks the set. drift, inside a card
 * with the `group/card` class, moves each shape a few pixels while that card is hovered or focused,
 * and nothing with reduced motion. It is decorative and carries no words: the card's link names the
 * drop.
 */
export default function DropPicture({ slug, drift = false, className = '' }: { slug: string; drift?: boolean; className?: string }) {
  const pic = useMemo(() => pictureOf(slug), [slug])
  const vars = useMemo(() => {
    const v: Vars = {}
    pic.light.forEach((c, i) => (v[`--gl${i}`] = c))
    pic.dark.forEach((c, i) => (v[`--gd${i}`] = c))
    return v
  }, [pic])
  return (
    <div aria-hidden="true" data-variant={pic.variant} className={cn('drop-picture relative aspect-[16/10] w-full overflow-hidden', className)} style={vars}>
      <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="xMidYMid slice" focusable="false" className="block size-full">
        {pic.shapes.map((s, i) => (
          <g key={i} className={cn('drop-picture-shape', drift && DRIFT)} style={{ '--dx': `${s.drift.dx.toFixed(1)}px`, '--dy': `${s.drift.dy.toFixed(1)}px`, '--rot': `${s.drift.rot.toFixed(1)}deg` } as Vars}>
            {createElement(s.el, { ...s.attrs, ...paintOf(s), opacity: s.opacity })}
          </g>
        ))}
      </svg>
    </div>
  )
}
