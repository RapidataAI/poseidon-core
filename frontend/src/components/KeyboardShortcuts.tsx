import { useState } from 'react'
import { Link } from 'react-router-dom'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { ShortcutList } from '@/components/ShortcutList'
import { shortcutSheet, useKeyCommand } from '@/lib/keymap'

// KeyboardShortcuts is the sheet ? opens over any layout: every key that is on, explained, dimmed
// where nothing on this page uses it, and the keymaps that are switched off.
export function KeyboardShortcuts({ defaultOpen = false }: { defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  useKeyCommand('help.open', () => setOpen(true))
  const off = open ? shortcutSheet().off : []

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent className="max-h-[80vh] grid-rows-[auto_minmax(0,1fr)_auto] gap-0 overflow-hidden p-0">
        <div className="border-b border-border-hairline px-5 py-4 pr-12">
          <DialogTitle className="type-title">Keyboard shortcuts</DialogTitle>
          <DialogDescription className="mt-1 type-meta text-text-muted">
            Single keys work while you are not typing (NORMAL); the line under the message box says which mode you are in.
            Dimmed keys do nothing on this page.
          </DialogDescription>
        </div>
        <div className="scroll min-h-0 overflow-y-auto px-5 py-3">{open && <ShortcutList />}</div>
        <div className="space-y-1 border-t border-border-hairline px-5 py-3 type-meta text-text-muted">
          {off.map((k) => (
            <p key={k.id}>
              {k.offHint?.text}{' '}
              <Link
                to={k.offHint?.to ?? '/settings'}
                onClick={() => setOpen(false)}
                className="text-text-body underline underline-offset-2 hover:text-text-strong"
              >
                Switch on
              </Link>
            </p>
          ))}
          {off.length === 0 && (
            <p>
              Every key, and the switch for the vim ones, is also in{' '}
              <Link
                to="/settings/keyboard"
                onClick={() => setOpen(false)}
                className="text-text-body underline underline-offset-2 hover:text-text-strong"
              >
                Settings › Keyboard
              </Link>
              .
            </p>
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}
