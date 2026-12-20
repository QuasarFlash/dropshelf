import { useEffect, useRef, useState } from 'react'
import type { Drop, Version } from '../../api/types'
import { useDeploy } from '../../hooks/useDeploy'
import VersionList from '../drop/VersionList'
import OutcomeCard from '../../deploy/OutcomeCard'
import UploadRow from '../../deploy/UploadRow'

/**
 * Versions is the panel's second tab (design-system.html, Versions): the drop's timeline, with New
 * version for whoever may edit it and this session's upload above the timeline while it is on its
 * way. Everyone who can open the drop reads its versions; only editors preview and publish them.
 */
export default function Versions({ drop, versions, edit, preview, onPreview, asked = false }: {
  drop: Drop
  versions: Version[]
  edit: boolean
  /** preview is the version the stage shows instead of the published one. */
  preview: Version | null
  onPreview: (v: Version) => void
  /** asked says the reader arrived at the versions (#versions, V, a status), which opens both folds. */
  asked?: boolean
}) {
  const deploy = useDeploy()
  // This drop's upload, if one is on its way: the row while it is in flight, the outcome card after.
  const inFlight = deploy.phase.name === 'zipping' || deploy.phase.name === 'uploading' || deploy.phase.name === 'publishing'
  const next = versions.reduce((n, v) => Math.max(n, v.version), 0) + 1
  // Arriving at the versions opens both folds: the viewer says so (asked), and focusing the tab's
  // body does too, for a second V on the same visit.
  const [open, setOpen] = useState(asked)
  // Adjusted during render rather than in an effect.
  const [wasAsked, setWasAsked] = useState(asked)
  if (wasAsked !== asked) {
    setWasAsked(asked)
    if (asked) setOpen(true)
  }
  const section = useRef<HTMLElement>(null)
  useEffect(() => {
    const el = section.current
    if (!el) return
    const opened = (e: FocusEvent) => e.target === el && setOpen(true)
    el.addEventListener('focus', opened)
    return () => el.removeEventListener('focus', opened)
  }, [])
  return (
    <section ref={section} data-section="versions" tabIndex={-1} className="px-4 pt-3.5 pb-6 outline-none">
      <VersionList
        slug={drop.slug}
        liveUrl={drop.url}
        revealed={open}
        canManage={edit}
        previewing={preview?.id}
        onPreview={onPreview}
        onNewVersion={edit ? () => deploy.newVersion(drop.slug, drop.currentDeploy?.id) : undefined}
        outcome={edit && deploy.current?.slug === drop.slug ? inFlight ? <UploadRow next={next} /> : <OutcomeCard /> : undefined}
      />
    </section>
  )
}
