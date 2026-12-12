import type { ReactNode } from 'react'
import { cn } from '../ui/cn'

/**
 * SignInFrame is the column every screen without a session shares (design/components/sign-in.md):
 * the object at the top that says where you are, one heading, one line, at most one notice, the one
 * action, a line under it, and the instance's address at the foot of the window. The screens differ
 * only in what they put in it.
 *
 * The object answers the action: while the action is hovered or keyboard-focused, the mark's drop
 * lands on its shelf (index.css, logo-land) and a drop picture's shapes drift, as they do on a card.
 * Nothing moves with reduced motion. alert puts the heading and the line in an alert region, for a
 * screen that is itself the news, such as a server that did not answer.
 */
export default function SignInFrame({
  hero,
  title,
  line,
  notice,
  action,
  foot,
  alert = false,
}: {
  hero: ReactNode
  title: ReactNode
  line: ReactNode
  notice?: ReactNode
  action: ReactNode
  foot?: ReactNode
  alert?: boolean
}) {
  const host = typeof window === 'undefined' ? '' : window.location.host
  const words = (
    <>
      <h1 className="text-xl leading-7 font-semibold tracking-[-.015em] text-balance">{title}</h1>
      <p className="mt-1.5 text-sm text-text-muted">{line}</p>
    </>
  )
  return (
    <main className="flex min-h-svh flex-col items-center px-4">
      <div className="flex w-full flex-1 flex-col items-center justify-center pt-12 pb-8">
        <FrameColumn className="max-w-[380px]">
          <div className="mb-8 flex justify-center">{hero}</div>
          {alert ? <div role="alert">{words}</div> : words}
          {notice}
          <div className="mt-6">{action}</div>
          {foot}
        </FrameColumn>
      </div>
      {host && <p className="pb-5 font-mono text-xs text-faint">{host}</p>}
    </main>
  )
}

/**
 * FrameColumn is the column itself, which Not found shares inside the shell (design/components/not-found.md):
 * full width up to the className's max-width, text centred, rising 8px into place as it appears. The
 * object answers the one action's hover and keyboard focus. Nothing moves with reduced motion.
 */
export function FrameColumn({ className, children }: { className?: string; children: ReactNode }) {
  return (
    <div
      className={cn(
        'w-full text-center',
        // The column rises 8px into place as it appears; with reduced motion it simply appears.
        'motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-2 motion-safe:duration-[220ms] motion-safe:ease-v2',
        // The object answers the one action's hover and keyboard focus (sign-in.md, Motion).
        'motion-safe:[&:has(a:hover,button:hover)_.logo-drop]:animate-[logo-land_0.9s_cubic-bezier(0.3,0.7,0.4,1)_both]',
        'motion-safe:[&:has(a:focus-visible,button:focus-visible)_.logo-drop]:animate-[logo-land_0.9s_cubic-bezier(0.3,0.7,0.4,1)_both]',
        'motion-safe:[&:has(a:hover,button:hover)_.drop-picture-shape]:[transform:translate(var(--dx),var(--dy))_rotate(var(--rot))]',
        'motion-safe:[&:has(a:focus-visible,button:focus-visible)_.drop-picture-shape]:[transform:translate(var(--dx),var(--dy))_rotate(var(--rot))]',
        className,
      )}
    >
      {children}
    </div>
  )
}

/**
 * Notice is the one line of news above the action (design-system.html, Callouts): an icon and a
 * sentence on a soft grey fill with no border. Teal is kept for the action below it.
 */
export function Notice({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return (
    <div role="status" className="mt-6 flex items-start gap-2.5 rounded-card bg-sunken px-3 py-2.5 text-left text-label [&>svg]:mt-0.5 [&>svg]:size-4 [&>svg]:shrink-0 [&>svg]:text-text-muted">
      {icon}
      <span>{children}</span>
    </div>
  )
}

/** StatusCircle is the empty state's icon tile (design-system.html, Empty states): 40px of --sunken with a hairline, the icon muted. */
export function StatusCircle({ children }: { children: ReactNode }) {
  return (
    <span aria-hidden="true" className="grid size-10 place-items-center rounded-card bg-sunken text-text-muted shadow-[inset_0_0_0_1px_var(--line)] [&>svg]:size-[18px]">
      {children}
    </span>
  )
}
