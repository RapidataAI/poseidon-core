import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { ChevronRight, LogOut, Settings } from 'lucide-react'
import { useUser } from '@/api/hooks'
import { Avatar } from '@/components/Avatar'
import {
  Sheet,
  SheetContent,
  SheetTitle,
  SheetTrigger,
} from '@/components/ui/sheet'

// AccountSheet collapses the desktop top-right cluster (settings and account)
// into a single tap target for the mobile shell: the user's avatar opens a bottom
// sheet holding Settings and Sign out. Desktop keeps the rail's cluster, so this
// is rendered `md:hidden` by its callers.
export function AccountSheet({ className }: { className?: string }) {
  const { data: user } = useUser()
  const navigate = useNavigate()
  const [open, setOpen] = useState(false)

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger
        aria-label="Account"
        className={className ?? 'flex-none rounded-full'}
      >
        <Avatar name={user?.name} email={user?.email} sizePx={30} />
      </SheetTrigger>
      <SheetContent side="bottom" showCloseButton={false} className="gap-3 p-4 pb-[max(1rem,env(safe-area-inset-bottom))]">
        <div className="mx-auto mb-1 h-1 w-9 flex-none rounded-full bg-border-strong" />
        <SheetTitle className="sr-only">Account</SheetTitle>

        <div className="flex items-center gap-3 px-1">
          <Avatar name={user?.name} email={user?.email} sizePx={40} />
          <div className="min-w-0">
            <div className="truncate type-ui font-semibold text-text-strong">{user?.name || 'Signed in'}</div>
            {user?.email && <div className="truncate type-meta text-text-muted">{user.email}</div>}
          </div>
        </div>

        <div className="flex flex-col overflow-hidden rounded-xl border border-border-hairline">
          <button
            onClick={() => {
              setOpen(false)
              navigate('/settings')
            }}
            className="flex items-center gap-3 border-b border-border-hairline px-4 py-3.5 text-left active:bg-surface-hover"
          >
            <Settings size={16} className="text-text-muted" />
            <span className="flex-1 type-ui font-medium text-text-body">Settings</span>
            <ChevronRight size={16} className="text-text-faint" />
          </button>
          <form method="post" action="/auth/logout">
            <button
              type="submit"
              className="flex w-full items-center gap-3 px-4 py-3.5 text-left active:bg-surface-hover"
            >
              <LogOut size={16} className="text-text-muted" />
              <span className="flex-1 type-ui font-medium text-text-body">Sign out</span>
            </button>
          </form>
        </div>
      </SheetContent>
    </Sheet>
  )
}
