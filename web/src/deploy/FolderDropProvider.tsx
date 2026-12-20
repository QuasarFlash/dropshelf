import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { FolderDropContext, type FolderDropState } from '../hooks/useFolderDrop'
import { collectFromDataTransfer, type Collection } from '../lib/collect'
import { carriesFiles } from '../lib/drag'
import type { Pending } from '../hooks/useDeploy'

/**
 * FolderDropProvider makes the whole page the drop target (design/components/drop-zone.md, "The
 * net"): while a folder is dragged over the document, `dragging` is true and the page tints; a drop
 * anywhere offers the collection with no target. The reader's own cards and rows bind themselves
 * with `bind(slug)` and become targets for a new version: the one under the pointer is `over`, and
 * a drop on it offers the collection with that slug.
 *
 * File drops are always prevented at the document, enabled or not, because the browser's default
 * for a dropped file is to navigate to it, which takes the page and whatever it holds with it.
 *
 * dragenter and dragleave come in pairs, one pair per element the drag crosses, so counting the
 * pairs is what tells a crossing apart from a drag that really left the window. Chrome leaves
 * relatedTarget null on dragleave, so the target itself cannot answer that question.
 */
export function FolderDropProvider({ enabled, pending, onDrop, children }: {
  enabled: boolean
  pending?: Pending | null
  onDrop: (c: Collection, target: string | null) => void
  children: ReactNode
}) {
  const [dragging, setDragging] = useState(false)
  const [over, setOver] = useState<string | null>(null)
  const depth = useRef(0)
  // A directory walk may finish after the user has opened another dialog, replaced the
  // files or cancelled. Never attach those files to a different draft and its note.
  const selection = useRef<Promise<Collection> | null>(null)
  useLayoutEffect(() => {
    return () => { selection.current = null }
  }, [pending, enabled])
  const latest = useRef({ enabled, onDrop })
  useLayoutEffect(() => {
    latest.current = { enabled, onDrop }
  })

  const collect = useCallback((data: DataTransfer, target: string | null) => {
    const walk = collectFromDataTransfer(data)
    selection.current = walk
    void walk.then((files) => {
      if (selection.current !== walk) return
      selection.current = null
      latest.current.onDrop(files, target)
    })
  }, [])

  useEffect(() => {
    const enter = (e: DragEvent) => {
      if (!carriesFiles(e.dataTransfer)) return
      e.preventDefault()
      depth.current++
      if (latest.current.enabled) setDragging(true)
    }
    const over_ = (e: DragEvent) => {
      if (!carriesFiles(e.dataTransfer)) return
      e.preventDefault()
    }
    const leave = (e: DragEvent) => {
      if (!carriesFiles(e.dataTransfer)) return
      depth.current = Math.max(0, depth.current - 1)
      if (depth.current === 0) {
        setDragging(false)
        setOver(null)
      }
    }
    const drop = (e: DragEvent) => {
      if (!carriesFiles(e.dataTransfer)) return
      e.preventDefault()
      depth.current = 0
      setDragging(false)
      setOver(null)
      if (!latest.current.enabled || !e.dataTransfer) return
      collect(e.dataTransfer, null)
    }
    document.addEventListener('dragenter', enter)
    document.addEventListener('dragover', over_)
    document.addEventListener('dragleave', leave)
    document.addEventListener('drop', drop)
    return () => {
      document.removeEventListener('dragenter', enter)
      document.removeEventListener('dragover', over_)
      document.removeEventListener('dragleave', leave)
      document.removeEventListener('drop', drop)
    }
  }, [collect])

  const value = useMemo<FolderDropState>(
    () => ({
      dragging,
      over,
      bind: (slug) => ({
        onDragEnter: (e) => {
          if (!carriesFiles(e.dataTransfer) || !latest.current.enabled) return
          setOver(slug)
        },
        onDragOver: (e) => {
          if (!carriesFiles(e.dataTransfer)) return
          e.preventDefault()
          if (latest.current.enabled && over !== slug) setOver(slug)
        },
        onDragLeave: (e) => {
          // Leaving for a child of the same card is not leaving the card.
          const next = e.relatedTarget as Node | null
          if (next && e.currentTarget.contains(next)) return
          setOver((o) => (o === slug ? null : o))
        },
        onDrop: (e) => {
          if (!carriesFiles(e.dataTransfer)) return
          e.preventDefault()
          // The document's own drop handler must not offer this one a second time.
          e.stopPropagation()
          depth.current = 0
          setDragging(false)
          setOver(null)
          if (!latest.current.enabled) return
          collect(e.dataTransfer, slug)
        },
      }),
    }),
    [dragging, over, collect],
  )

  return <FolderDropContext.Provider value={value}>{children}</FolderDropContext.Provider>
}

