import { CircleAlert, CircleCheck } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { detailOf } from '../../api/client'
import { useDeleteDrop } from '../../api/queries'
import type { Drop } from '../../api/types'
import Button from '../ui/Button'
import { Input } from '../ui/Input'

/**
 * DeleteSection is the last row in Settings for the owner and admins. Delete… replaces that
 * row with an inline confirmation. The reader must type the drop's name to enable Delete forever.
 * Deleting closes the viewer. Arriving from a drop's Delete… (asked) opens the confirmation at once.
 */
export default function DeleteSection({ drop, onDeleted, asked = false }: { drop: Drop; onDeleted: () => void; asked?: boolean }) {
  const id = useId()
  const [open, setOpen] = useState(asked)
  const [wasAsked, setWasAsked] = useState(asked)
  if (wasAsked !== asked) {
    setWasAsked(asked)
    if (asked) setOpen(true)
  }
  const [typed, setTyped] = useState('')
  const field = useRef<HTMLInputElement>(null)
  const opener = useRef<HTMLButtonElement>(null)
  const del = useDeleteDrop(drop.slug, { onDeleted })

  useEffect(() => {
    if (open) field.current?.focus()
  }, [open])

  const matches = typed === drop.slug
  function keep() {
    setOpen(false)
    setTyped('')
    del.reset()
    requestAnimationFrame(() => opener.current?.focus())
  }

  return (
    <section data-section="delete" aria-labelledby={`${id}-heading`}>
      {!open ? (
        <div className="flex items-center gap-3 p-3 text-label">
          <div className="grid min-w-0 flex-1">
            <h3 id={`${id}-heading`} className="font-semibold">
              Delete this drop
            </h3>
            <span className="text-xs text-text-muted">This drop, all versions, all its saved data and its uploaded assets will be deleted forever.</span>
          </div>
          <Button ref={opener} variant="danger" size="sm" className="min-w-17" onClick={() => setOpen(true)}>
            Delete…
          </Button>
        </div>
      ) : (
        <form
          aria-label={`Confirm deleting ${drop.slug}`}
          className="grid gap-2.5 bg-danger-soft p-3 text-label animate-in fade-in slide-in-from-bottom-1 duration-200 motion-reduce:animate-none"
          onSubmit={(e) => {
            e.preventDefault()
            if (matches) del.mutate()
          }}
        >
          <h3 id={`${id}-heading`} className="sr-only">
            Delete this drop
          </h3>
          <p className="flex items-center gap-1.5 font-semibold text-danger">
            <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
            This cannot be undone.
          </p>
          <div className="grid gap-1.5">
            <label htmlFor={`${id}-confirm`} className="block font-normal">
              Type{' '}
              <code className="inline-block max-w-full rounded-sm bg-surface px-1.5 py-0.5 align-middle font-mono text-xs font-medium text-text [overflow-wrap:anywhere]">{drop.slug}</code>{' '}
              to confirm
            </label>
            <div className="relative">
              <Input
                ref={field}
                id={`${id}-confirm`}
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                // Esc in the field puts the question away and leaves the viewer open.
                data-escape-stays
                onKeyDown={(e) => {
                  if (e.key === 'Escape' && !del.isPending) {
                    e.stopPropagation()
                    keep()
                  }
                }}
                autoComplete="off"
                autoCapitalize="off"
                spellCheck={false}
                className="w-full pr-9 font-mono"
              />
              {/* A check once the name matches, so the reader knows Delete forever is ready. */}
              {matches && <CircleCheck aria-hidden="true" className="absolute top-1/2 right-2.5 size-4 -translate-y-1/2 text-success" />}
            </div>
          </div>
          {del.isError && (
            <p role="alert" className="text-danger">
              {detailOf(del.error)}
            </p>
          )}
          <div className="grid grid-cols-2 gap-1.5">
            <Button variant="secondary" onClick={keep} disabled={del.isPending}>
              Keep it
            </Button>
            {/* Filled once it is ready: the one irreversible action here. */}
            <Button type="submit" variant="danger" disabled={!matches} loading={del.isPending} className="enabled:bg-danger enabled:text-danger-fg">
              Delete forever
            </Button>
          </div>
        </form>
      )}
    </section>
  )
}
