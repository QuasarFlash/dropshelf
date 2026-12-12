import { SquareMousePointer } from 'lucide-react'
import Button from '../ui/Button'
import Tooltip from '../ui/Tooltip'
import PinGlyph from './PinGlyph'

/** Both composers edit the same set. The panel already shows its count in the attachment chip. */
export default function SpotButton({ count, onEdit, showCount = false, disabled }: {
  count: number
  onEdit: () => void
  showCount?: boolean
  disabled: boolean
}) {
  const grouped = count > 1
  const name = grouped ? 'Edit spots' : 'Add another spot'
  return (
    <Tooltip label={name}>
      <Button
        size={showCount && grouped ? 'sm' : 'icon-sm'}
        variant="ghost"
        aria-label={name}
        onClick={onEdit}
        disabled={disabled}
        className="text-accent-text hover:bg-accent-soft hover:text-accent-text [&_svg]:size-4"
      >
        {grouped ? <SquareMousePointer aria-hidden="true" /> : <PinGlyph />}
        {showCount && grouped && <span>{count} spots</span>}
      </Button>
    </Tooltip>
  )
}
