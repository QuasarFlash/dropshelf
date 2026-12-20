import { Building2, FolderUp, Lock, Upload, Users } from 'lucide-react'
import { formatLimit } from '../lib/format'
import { useEffect, useId, useState, type ReactNode } from 'react'
import type { Instance, Visibility } from '../api/types'
import { segRadio, segRadioTrack } from '../components/RetentionSelector'
import Suggestions from '../components/Suggestions'
import Button from '../components/ui/Button'
import Dialog from '../components/ui/Dialog'
import DatePicker from '../components/ui/DatePicker'
import { Input, Textarea } from '../components/ui/Input'
import { cn } from '../components/ui/cn'
import type { Pending, PutRequest } from '../hooks/useDeploy'
import { slugTones, useSlugCheck } from '../hooks/useSlugCheck'
import { suggestedName } from '../lib/checks'
import { strippedRoot } from '../lib/collect'
import { DESCRIPTION_LIMIT, NAME_LIMIT, pageMeta } from '../lib/page'
import { daysOf, daysUntil, endDay, isoDay, keepLabel, keepShort } from '../lib/retention'
import FolderRow from './FolderRow'
import InviteField, { EMAIL, type Invites } from './InviteField'

const NOTE_LIMIT = 200
const DAY = 86_400_000

// Who can view in the design's words and icons (design-system.html, Writing): Organization is the
// API's public. Private and Organization say what they mean in one line; Restricted shows the people
// field instead.
const visWords: Record<Visibility, { word: string; icon: ReactNode; note: string }> = {
  private: { word: 'Private', icon: <Lock aria-hidden="true" />, note: 'Only you and admins can open it.' },
  restricted: { word: 'Restricted', icon: <Users aria-hidden="true" />, note: 'Only people you add can open it.' },
  public: { word: 'Organization', icon: <Building2 aria-hidden="true" />, note: 'Every member can open it.' },
}

function Track({ label, name, value, options, onChange }: { label: string; name: string; value: string; options: { value: string; label: string; short?: string; icon?: ReactNode }[]; onChange: (v: string) => void }) {
  return (
    <div role="radiogroup" aria-labelledby={label} className={cn(segRadioTrack, '@container/track')}>
      {options.map((o) => (
        <label key={o.value} className={cn(segRadio, '@max-[370px]/track:flex-auto @max-[370px]/track:gap-0.5 @max-[370px]/track:px-1 @max-[280px]/track:px-0.5 @max-[280px]/track:text-xs')}>
          <input type="radio" name={name} value={o.value} checked={value === o.value} onChange={() => onChange(o.value)} aria-label={o.label} className="sr-only" />
          {o.icon}
          {o.short ? (
            <>
              <span className="@max-[330px]/track:hidden">{o.label}</span>
              <span className="hidden @max-[330px]/track:inline">{o.short}</span>
            </>
          ) : o.label}
        </label>
      ))}
    </div>
  )
}

const fieldLabel = 'text-label font-medium'

/**
 * New drop and New version share the file picker and optional version note. A new version
 * is always a draft. Only a new drop needs the address check, page metadata and settings.
 */
export default function DeployDialog({
  pending,
  instance,
  initialSlug,
  refusal,
  onPut,
  onDiscard,
  onUseRoot,
  onChooseAnother,
  onChooseZip,
}: {
  pending: Pending
  instance: Instance
  initialSlug?: string
  /** refusal is the server's sentence for the last attempt, shown under the address, where the way on is. */
  refusal?: string
  onPut: (req: PutRequest) => void
  onDiscard: () => void
  onUseRoot: () => void
  onChooseAnother: () => void
  /** onChooseZip opens the zip picker for the first selection or a replacement zip. */
  onChooseZip?: () => void
}) {
  const id = useId()
  const version = pending.forSlug
  const [noteText, setNoteText] = useState(pending.initialNote ?? '')
  // As in deploy.CheckNote, count Unicode code points after trimming. A native maxlength
  // would count some characters twice and silently truncate a pasted note.
  const noteValue = noteText.trim()
  const count = Array.from(noteValue).length
  const noteError = /[\p{Cc}\p{Zl}\p{Zp}]/u.test(noteValue)
    ? 'Use one line of text without control characters.'
    : count > NOTE_LIMIT ? `Use ${NOTE_LIMIT} characters or fewer.` : ''
  const noteField = (
    <div className="grid min-w-0 gap-1.5">
      <div className="flex items-baseline justify-between gap-2">
        <label htmlFor={`${id}-version-note`} className={fieldLabel}>
          Version note <span className="ml-1 font-normal text-faint">Optional</span>
        </label>
        <span id={`${id}-count`} className={cn('font-mono text-xs tabular-nums', count > NOTE_LIMIT ? 'text-danger' : 'text-text-muted')}>
          {count} / {NOTE_LIMIT}
        </span>
      </div>
      <Input
        id={`${id}-version-note`}
        value={noteText}
        onChange={(e) => setNoteText(e.target.value)}
        placeholder="What changed?"
        autoComplete="off"
        invalid={!!noteError}
        aria-describedby={noteError ? `${id}-note-error` : `${id}-count`}
        className="min-w-0 w-full"
      />
      {noteError && <p id={`${id}-note-error`} role="alert" className="text-xs text-danger">{noteError}</p>}
    </div>
  )
  const files = pending.collection ? (
    <FolderRow pending={pending} onUseRoot={onUseRoot} onChooseAnother={pending.collection.kind === 'zip' && onChooseZip ? onChooseZip : onChooseAnother} />
  ) : (
    <ChooseWell limit={instance.limits.maxZipBytes} onChoose={onChooseAnother} onChooseZip={onChooseZip} />
  )
  const ready = pending.collection !== null && pending.check === null && !noteError
  if (version) {
    return (
      <Dialog
        open
        onOpenChange={(open) => {
          if (!open) onDiscard()
        }}
        icon={<FolderUp />}
        title={`New version of ${version}`}
        description="Upload a draft to review before publishing."
        footer={
          <>
            <Button variant="secondary" onClick={onDiscard}>Cancel</Button>
            <Button type="submit" form={`${id}-form`} disabled={!ready}>
              <Upload aria-hidden="true" />
              Upload draft
            </Button>
          </>
        }
      >
        <form
          id={`${id}-form`}
          className="grid grid-cols-1 gap-3.5"
          onSubmit={(e) => {
            e.preventDefault()
            if (ready) onPut({ forSlug: version, note: noteValue || undefined })
          }}
        >
          {files}
          {noteField}
        </form>
      </Dialog>
    )
  }
  return (
    <NewDropDialog
      instance={instance}
      collection={pending.collection}
      initialSlug={initialSlug}
      refusal={refusal}
      onPut={onPut}
      onDiscard={onDiscard}
      files={files}
      noteField={noteField}
      versionNote={noteValue || undefined}
      ready={ready}
    />
  )
}

function NewDropDialog({ instance, collection, initialSlug, refusal, onPut, onDiscard, files, noteField, versionNote, ready }: {
  instance: Instance
  collection: Pending['collection']
  initialSlug?: string
  refusal?: string
  onPut: (req: PutRequest) => void
  onDiscard: () => void
  files: ReactNode
  noteField: ReactNode
  versionNote?: string
  ready: boolean
}) {
  const id = useId()
  const [slug, setSlugState] = useState(() => initialSlug ?? (collection ? suggestedName(collection) : ''))
  // The address follows the folder until a person types one: New drop can open before its folder.
  const [slugTouched, setSlugTouched] = useState(initialSlug !== undefined)
  const setSlug = (v: string) => {
    setSlugTouched(true)
    setSlugState(v)
  }
  useEffect(() => {
    if (collection && !slugTouched) setSlugState(suggestedName(collection))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [collection])
  // A new drop starts Private and kept Forever, whatever the last one was: the person opens it up on
  // purpose. Where the instance offers neither, the closest it does: Restricted, and its default length.
  const allowPrivate = instance.visibility?.allowPrivate ?? false
  const [retention, setRetention] = useState<string>(() => (instance.retention.allowForever ? 'forever' : instance.retention.default))
  const [visibility, setVisibility] = useState<Visibility>('private')
  const shownVisibility: Visibility = visibility === 'private' && !allowPrivate ? 'restricted' : visibility
  // Name and Description, prefilled from the folder's index.html once it has been read. A field a
  // person touched is theirs from then on; an untouched empty field is not sent at all, so the
  // server takes the page's (design 2026-10-18 section 2).
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [touched, setTouched] = useState({ name: false, description: false })
  useEffect(() => {
    let on = true
    void pageOf(collection).then((m) => {
      if (!on || !m) return
      setName((v) => (v === '' ? m.title : v))
      setDescription((v) => (v === '' ? m.description : v))
    })
    return () => {
      on = false
    }
  }, [collection])

  // People to add under Restricted, sent once the drop exists; not remembered between drops.
  const [invites, setInvites] = useState<Invites>({ emails: [], role: 'viewer' })
  // Custom chosen on a length that is also a preset (30 days) stays Custom until a preset is chosen.
  const [pickCustom, setPickCustom] = useState(false)
  const now = new Date()
  const { shape, note, ok: slugOk, suggestions } = useSlugCheck(slug)
  const nameOk = shape === 'empty' || slugOk
  const inviting = shownVisibility === 'restricted' && invites.emails.length > 0
  const invitesOk = !inviting || invites.emails.every((e) => EMAIL.test(e))
  const canPut = ready && nameOk && invitesOk
  // The remembered retention has to be one the instance still offers.
  const keep = instance.retention.presets.includes(retention) || (retention === 'forever' && instance.retention.allowForever) || /^\d+d$/.test(retention) ? retention : instance.retention.default
  // Custom is any length that is not a preset: its last day is a date field under the track, bounded by maxCustom.
  const custom = pickCustom || (keep !== 'forever' && !instance.retention.presets.includes(keep))
  const maxDays = daysOf(instance.retention.maxCustom)
  const keepOptions = [
    ...instance.retention.presets.map((v) => ({ value: v, label: keepLabel(v), short: keepShort(v) })),
    ...(instance.retention.allowForever ? [{ value: 'forever', label: 'Forever' }] : []),
    { value: 'custom', label: 'Custom' },
  ]
  const until = keep === 'forever' ? 'Until you delete it' : endDay(new Date(now.getTime() + daysOf(keep) * DAY), now)
  const visOptions = (allowPrivate ? (['private', 'restricted', 'public'] as const) : (['restricted', 'public'] as const)).map((v) => ({ value: v, label: visWords[v].word, icon: visWords[v].icon }))

  // The name goes with the create for free, prefilled or typed. The description is a second request,
  // so an untouched prefill is left to the server, which fills the same words from the same page; one
  // the person edited or cleared is sent. publish false uploads v1 as a draft.
  function put(publish: boolean) {
    if (!canPut) return
    onPut({
      slug,
      note: versionNote,
      retention: keep,
      visibility: shownVisibility,
      name: touched.name || name !== '' ? name : undefined,
      description: touched.description ? description : undefined,
      publish,
      ...(inviting ? { invites } : {}),
    })
  }
  function submit(e: React.FormEvent) {
    e.preventDefault()
    put(true)
  }

  const bad = note?.tone === 'bad'
  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (!o) onDiscard()
      }}
      icon={<FolderUp />}
      title="New drop"
      size="lg"
      footer={
        <>
          {/* A draft is v1 uploaded and not live; the card then reads Draft v1 and Publish waits in Versions. */}
          <Button variant="ghost" onClick={() => put(false)} disabled={!canPut} className="mr-auto" title="Uploads v1 without putting it online">
            Publish as draft
          </Button>
          <div className="flex gap-2">
            <Button variant="secondary" onClick={onDiscard}>
              Cancel
            </Button>
            <Button type="submit" form={`${id}-form`} disabled={!canPut}>
              <Upload aria-hidden="true" />
              Publish
            </Button>
          </div>
        </>
      }
    >
      <form id={`${id}-form`} onSubmit={submit} className="grid grid-cols-1 gap-3.5">
        {files}
        <div className="grid gap-1.5">
          <label htmlFor={`${id}-slug`} className={fieldLabel}>
            Address
          </label>
          {/* The address and its suffix are one box with one focus ring, so the right edge always shows. */}
          <div
            className={cn(
              'flex h-8 items-stretch overflow-hidden rounded-md border bg-surface transition-[border-color,box-shadow] duration-[120ms] focus-within:border-focus focus-within:shadow-[0_0_0_3px_color-mix(in_srgb,var(--focus)_22%,transparent)]',
              bad ? 'border-danger' : 'border-line-field hover:border-text-muted',
            )}
          >
            <input
              id={`${id}-slug`}
              value={slug}
              onChange={(e) => setSlug(e.target.value.trim().toLowerCase())}
              // Enter publishes from the address, as it did when it was the form's only field; the
              // Publish button sits in the footer, outside the form's own markup.
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  put(true)
                }
              }}
              aria-describedby={`${id}-note`}
              aria-invalid={bad || undefined}
              className="min-w-0 flex-1 bg-transparent px-2.5 font-mono text-xs text-text outline-none placeholder:text-faint"
              placeholder="any-name"
              autoComplete="off"
              spellCheck={false}
            />
            <span className="grid shrink-0 place-items-center border-l border-line bg-sunken px-2.5 font-mono text-xs whitespace-nowrap text-text-muted">.{instance.baseDomain}</span>
          </div>
          {/* Always rendered so the live region is in the page before its text changes, and the tone
              is never the only signal: the sentence itself says what the answer is. */}
          <p id={`${id}-note`} aria-live="polite" className={cn('min-h-4 text-xs', note ? slugTones[note.tone] : 'text-text-muted')}>
            {note?.text ?? (shape === 'empty' ? 'Empty picks an address for you.' : '')}
          </p>
          {suggestions && <Suggestions suggestions={suggestions} onPick={setSlug} />}
          {refusal && (
            <p role="alert" className="mt-0.5 rounded-card bg-danger-soft px-3 py-2 text-label text-danger">
              {refusal}
            </p>
          )}
        </div>
        <div className="grid gap-1.5">
          <label htmlFor={`${id}-name`} className={fieldLabel}>
            Name
          </label>
          <Input
            id={`${id}-name`}
            value={name}
            maxLength={NAME_LIMIT}
            onChange={(e) => {
              setName(e.target.value)
              setTouched((t) => ({ ...t, name: true }))
            }}
            className="w-full"
            autoComplete="off"
          />
        </div>
        <div className="grid gap-1.5">
          <label htmlFor={`${id}-description`} className={fieldLabel}>
            Description <span className="ml-1 font-normal text-faint">Optional</span>
          </label>
          <Textarea
            id={`${id}-description`}
            value={description}
            maxLength={DESCRIPTION_LIMIT}
            rows={2}
            placeholder="What this drop is for"
            onChange={(e) => {
              setDescription(e.target.value)
              setTouched((t) => ({ ...t, description: true }))
            }}
            className="block w-full"
          />
        </div>
        {noteField}
        <div className="grid gap-1.5">
          <p className="flex items-baseline justify-between gap-2">
            <span id={`${id}-keep`} className={fieldLabel}>
              Stays online
            </span>
            <span className="text-xs text-text-muted">
              {keep === 'forever' ? (
                until
              ) : (
                <>
                  Until <b className="font-medium text-text">{until}</b>
                </>
              )}
            </span>
          </p>
          <Track
            label={`${id}-keep`}
            name={`${id}-keep-r`}
            value={custom ? 'custom' : keep}
            options={keepOptions}
            onChange={(v) => {
              setPickCustom(v === 'custom')
              if (v !== 'custom') setRetention(v)
              else if (keep === 'forever') setRetention(`${Math.min(maxDays, daysOf(instance.retention.default) || 30)}d`)
            }}
          />
          {custom && (
            <div className="mt-0.5 flex items-center gap-2.5">
              <label htmlFor={`${id}-day`} className="shrink-0 text-xs text-text-muted">
                Last day online
              </label>
              <DatePicker
                id={`${id}-day`}
                label="Last day online"
                value={isoDay(new Date(now.getTime() + daysOf(keep) * DAY))}
                min={isoDay(new Date(now.getTime() + DAY))}
                max={isoDay(new Date(now.getTime() + maxDays * DAY))}
                onChange={(day) => {
                  const d = daysUntil(day, now)
                  if (Number.isFinite(d) && d >= 1 && d <= maxDays) setRetention(`${d}d`)
                }}
                className="min-w-0 flex-1"
              />
            </div>
          )}
        </div>
        <div className="grid gap-1.5">
          <p id={`${id}-vis`} className={fieldLabel}>
            Who can view
          </p>
          <Track label={`${id}-vis`} name={`${id}-vis-r`} value={shownVisibility} options={visOptions} onChange={(v) => setVisibility(v as Visibility)} />
          {/* Restricted asks who, here, so the people can open it as soon as it is online. */}
          {shownVisibility === 'restricted' ? <InviteField id={`${id}-invite`} value={invites} onChange={setInvites} /> : <p className="text-xs text-text-muted">{visWords[shownVisibility].note}</p>}
        </div>
      </form>
    </Dialog>
  )
}

/**
 * pageOf reads the collection's root index.html, the one the server will read, for the prefills: the
 * first 64 KB decoded strictly, so a page that is not UTF-8 prefills nothing rather than replacement
 * characters, which the server would never store.
 */
async function pageOf(c: Pending['collection']): Promise<{ title: string; description: string } | null> {
  if (!c) return null
  if (c.kind !== 'files' || !c.hasIndex) return null
  const root = strippedRoot(c.files.map((f) => f.path))
  const path = root === '' ? 'index.html' : `${root}/index.html`
  const index = c.files.find((f) => f.path === path)
  if (!index) return null
  try {
    const bytes = new Uint8Array(await index.file.slice(0, 64 * 1024).arrayBuffer())
    return pageMeta(new TextDecoder('utf-8', { fatal: true }).decode(trimPartialRune(bytes)))
  } catch {
    return null
  }
}

/** trimPartialRune drops an incomplete multi-byte sequence a 64 KB cut may have left at the end. */
function trimPartialRune(b: Uint8Array): Uint8Array {
  let end = b.length
  for (let i = 1; i <= 3 && end - i >= 0; i++) {
    const byte = b[end - i]
    if ((byte & 0xc0) !== 0x80) {
      const need = byte >= 0xf0 ? 4 : byte >= 0xe0 ? 3 : byte >= 0xc0 ? 2 : 1
      return need > i ? b.subarray(0, end - i) : b
    }
  }
  return b
}

/**
 * ChooseWell stands where the folder row goes until the files arrive (the
 * prototype's well): one button that opens the folder picker, a zip as the other way, and the drop
 * anywhere on the page still works. What was set above and below it stays when the folder arrives.
 */
function ChooseWell({ limit, onChoose, onChooseZip }: { limit: number; onChoose: () => void; onChooseZip?: () => void }) {
  // The size limit stays together when the hint wraps on a phone.
  return (
    <div className="flex items-center gap-3 rounded-card bg-sunken py-2.5 pr-3 pl-3 text-label text-text-muted shadow-[inset_0_0_0_1px_var(--line)]">
      <span aria-hidden="true" className="grid size-9 shrink-0 place-items-center rounded-md bg-surface text-accent-text shadow-[var(--e1),0_0_0_1px_var(--line)] [&_svg]:size-[18px]">
        <FolderUp />
      </span>
      <div className="grid min-w-0">
        <p>
          <button type="button" onClick={onChoose} className="font-semibold text-text hover:underline hover:underline-offset-[3px] focus-ring">
            Choose a folder
          </button>
          {onChooseZip && (
            <>
              {' '}
              or{' '}
              <button type="button" onClick={onChooseZip} className="font-medium text-accent-text underline underline-offset-[3px] focus-ring">
                a .zip
              </button>
            </>
          )}
        </p>
        <p className="text-xs">Or drop it anywhere on the page · <span className="whitespace-nowrap">up to {formatLimit(limit)}</span></p>
      </div>
    </div>
  )
}
