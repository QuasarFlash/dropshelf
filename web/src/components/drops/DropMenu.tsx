import ArchiveDialog from './ArchiveDialog'
import { Archive, Copy, ExternalLink, MoreHorizontal, Settings, Trash2, UserPlus } from 'lucide-react'
import { useRef, useState } from 'react'
import type { Drop, User } from '../../api/types'
import { useToast } from '../../hooks/useToast'
import { canAdminister, canEdit } from '../../lib/roles'
import { cn } from '../ui/cn'
import * as Menu from '../ui/Menu'
import type { OpenWhere } from './state'

/**
 * DropMenu is a drop's secondary actions behind one "more" button, the card's at the picture's top
 * right and the list row's at its end (design-system.html, Drop card and Lists and tables): Open in
 * new tab and Copy address for everyone; Share… for the owner and admins, which opens Who can
 * view; Settings for whoever may change the drop; and Delete… for the owner and admins, which opens
 * Delete this drop in Settings with its confirmation already asked, so the reader types the drop's
 * name to delete it. The caller hides the button until the card or row is hovered or focused; it
 * stays while its menu is open. Focus goes back to the button only when the keyboard closes the
 * menu: after a click or a tap the card or row returns to rest instead of staying raised.
 */
export default function DropMenu({ drop, me, onOpen, className }: { drop: Drop; me: User; onOpen: (where: OpenWhere) => void; className?: string }) {
  const [archiving, setArchiving] = useState(false)
  const trigger = useRef<HTMLButtonElement>(null)
  const toast = useToast()
  const administer = canAdminister(drop, me)
  const byPointer = useRef(false)

  async function copy() {
    try {
      await navigator.clipboard.writeText(drop.url)
      toast.show('Address copied')
    } catch {
      toast.show('Copy did not work')
    }
  }

  return (
    <>
      <Menu.Root>
        <Menu.Trigger ref={trigger} aria-label={`Actions for ${drop.slug}`} className={cn('grid cursor-pointer place-items-center rounded-md text-text-muted transition-colors duration-[120ms] hover:bg-hover hover:text-text focus-ring data-[state=open]:bg-press data-[state=open]:text-text [&_svg]:size-4', className)}>
          <MoreHorizontal aria-hidden="true" />
        </Menu.Trigger>
        <Menu.Content
          align="end"
          onPointerDown={() => (byPointer.current = true)}
          onPointerDownOutside={() => (byPointer.current = true)}
          onKeyDown={() => (byPointer.current = false)}
          onCloseAutoFocus={(e) => {
            if (byPointer.current) e.preventDefault()
            byPointer.current = false
          }}
        >
          <Menu.Item asChild>
            <a href={drop.url} target="_blank" rel="noopener noreferrer">
              <ExternalLink aria-hidden="true" />
              Open in new tab
            </a>
          </Menu.Item>
          <Menu.Item onSelect={() => void copy()}>
            <Copy aria-hidden="true" />
            Copy address
          </Menu.Item>
          {canEdit(drop, me) && (
            <>
              <Menu.Separator />
              {administer && (
                <Menu.Item onSelect={() => onOpen('access')}>
                  <UserPlus aria-hidden="true" />
                  Share…
                </Menu.Item>
              )}
              <Menu.Item onSelect={() => onOpen('settings')}>
                <Settings aria-hidden="true" />
                Settings
              </Menu.Item>
            </>
          )}
          {administer && (
            <>
              <Menu.Separator />
              {drop.archiveRevision && (
                <Menu.Item onSelect={() => setArchiving(true)}>
                  <Archive aria-hidden="true" />
                  Archive…
                </Menu.Item>
              )}
              <Menu.Item onSelect={() => onOpen('delete')} className="text-danger! [&_svg]:text-danger!">
                <Trash2 aria-hidden="true" />
                Delete…
              </Menu.Item>
            </>
          )}
        </Menu.Content>
      </Menu.Root>
    {archiving && <ArchiveDialog action="archive" drop={drop} fallbackFocus={trigger} onClose={() => setArchiving(false)} />}
    </>
  )
}
