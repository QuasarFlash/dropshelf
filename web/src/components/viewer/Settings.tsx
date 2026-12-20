import { useRef, useState } from 'react'
import type { Drop, Instance, User } from '../../api/types'
import { canAdminister, visibilityNote } from '../../lib/roles'
import Availability from './Availability'
import SharingPanel from '../drop/SharingPanel'
import { roleLabel, row } from '../drop/people'
import Avatar from '../ui/Avatar'
import { section, sectionHead, sectionTitle } from './box'
import DetailsForm from '../drop/DetailsForm'
import DataSection from './DataSection'
import Button from '../ui/Button'
import ArchiveDialog from '../drops/ArchiveDialog'
import DeleteSection from './DeleteSection'

/**
 * Settings is the panel's third tab, on drops the reader can edit (design-system.html, Drop
 * settings): sections divided by hairlines, each heading carrying its current value at its right so
 * the controls need no helper line. Details (name, address and description) share one Save since
 * they are typed; Stays online and Who can view act at once (the API has one call per setting), so
 * there is no Save bar for the panel. Archive and Delete share the last section after Data.
 */
export default function Settings({
  drop,
  me,
  instance,
  onDeleted,
  onRenamed,
  askDelete = false,
}: {
  drop: Drop
  me: User
  instance: Instance
  onDeleted: () => void
  onRenamed: (slug: string) => void
  /** askDelete says the reader arrived from Delete… (#delete), which opens the confirmation. */
  askDelete?: boolean
}) {
  const administer = canAdminister(drop, me)
  return (
    <div className="grid px-4 pt-2 pb-4">
      <section data-section="name" aria-labelledby="name-heading" className={section}>
        <div className={sectionHead}>
          <h3 id="name-heading" className={sectionTitle}>
            Details
          </h3>
        </div>
        {/* Name, address and description under one Save; key: another drop starts it afresh. */}
        <DetailsForm key={drop.slug} drop={drop} instance={instance} onRenamed={onRenamed} />
      </section>
      <section data-section="keep" tabIndex={-1} aria-labelledby="keep-heading" className={section}>
        {/* key: another drop's retention starts the control afresh, a half-picked date included. */}
        <Availability key={drop.slug} drop={drop} rules={instance.retention} owner={administer} headingId="keep-heading" />
      </section>
      <section data-section="access" tabIndex={-1} aria-labelledby="see-heading" className={section}>
        <div className={sectionHead}>
          <h3 id="see-heading" className={sectionTitle}>
            Who can view
          </h3>
        </div>
        {administer ? <SharingPanel drop={drop} me={me} /> : <ReaderAccess drop={drop} me={me} />}
      </section>
      <DataSection drop={drop} instance={instance} className={section} />
      {administer && (
        <DropActions key={drop.slug} drop={drop} onDeleted={onDeleted} asked={askDelete} />
      )}
    </div>
  )
}

// Both actions ask in place. Only one question can be open, including on arrival from #delete.
export function DropActions({ drop, onDeleted, asked = false }: { drop: Drop; onDeleted: () => void; asked?: boolean }) {
  const opener = useRef<HTMLButtonElement>(null)
  const [question, setQuestion] = useState<'archive' | 'delete' | null>(asked ? 'delete' : null)
  const [wasAsked, setWasAsked] = useState(asked)
  if (wasAsked !== asked) {
    setWasAsked(asked)
    if (asked) setQuestion('delete')
  }
  function cancelArchive() {
    setQuestion(null)
    requestAnimationFrame(() => opener.current?.focus())
  }

  return (
    <div className={section}>
      <div role="group" aria-label="Drop actions" className="overflow-hidden rounded-card shadow-[0_0_0_1px_var(--line)]">
        {!question && drop.archiveRevision && (
          <>
            <div className="flex items-center gap-3 p-3 text-label">
              <div className="min-w-0 flex-1">
                <h3 className="font-semibold">Archive this drop</h3>
                <p className="text-xs text-text-muted">Take it offline and keep its address reserved.</p>
              </div>
              <Button ref={opener} variant="secondary" size="sm" className="min-w-17" onClick={() => setQuestion('archive')}>
                Archive
              </Button>
            </div>
            <div className="mx-3 h-px bg-line" />
          </>
        )}
        {question === 'archive' ? (
          <ArchiveDialog inline action="archive" drop={drop} onClose={cancelArchive} onDone={onDeleted} />
        ) : (
          <DeleteSection drop={drop} onDeleted={onDeleted} open={question === 'delete'} onOpenChange={(open) => setQuestion(open ? 'delete' : null)} />
        )}
      </div>
    </div>
  )
}

/**
 * ReaderAccess is Who can view for an editor, who may not change it: the line on who can open the
 * drop, then the owner and the reader with their access, read only. The rest of the people list is
 * the owner's and admins' to read, so it is not asked for.
 */
function ReaderAccess({ drop, me }: { drop: Drop; me: User }) {
  const owner = drop.owner
  const role = drop.role === 'editor' || drop.role === 'viewer' ? drop.role : null
  return (
    <div className="grid gap-3">
      <p className="text-xs text-text-muted">{visibilityNote[drop.visibility]} Only the owner or an admin changes who can view it.</p>
      {drop.visibility !== 'private' && (
        <ul aria-label="People with access" className="grid">
          <li className={row}>
            <Avatar name={owner.name} email={owner.email} userId={owner.id} size={28} />
            <span className="grid min-w-0">
              <b className="truncate text-label font-medium">{owner.name || owner.email}</b>
              <span className="truncate text-xs text-text-muted">{owner.email}</span>
            </span>
            <span className="pr-2 text-xs text-text-muted">Owner</span>
          </li>
          {role && (
            <li className={row}>
              <Avatar name={me.name} email={me.email} userId={me.id} src={me.avatarUrl ?? me.picture} size={28} />
              <span className="grid min-w-0">
                <b className="truncate text-label font-medium">You</b>
                <span className="truncate text-xs text-text-muted">{me.email}</span>
              </span>
              <span className="pr-2 text-xs text-text-muted">{roleLabel[role]}</span>
            </li>
          )}
        </ul>
      )}
    </div>
  )
}
