import { Check, ChevronDown } from 'lucide-react'
import type { ShareRole } from '@/api/types'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import { ROLE_LABEL } from '../chatRowActions'
import { describeRole } from './session'

// RoleMenu picks a role by what it lets someone do; Remove, when offered, sits apart from the roles.
export function RoleMenu({
  role,
  prompts,
  label,
  onRole,
  onRemove,
  className,
}: {
  role: ShareRole
  prompts: boolean
  label: string
  onRole: (role: ShareRole) => void
  onRemove?: () => void
  className?: string
}) {
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        aria-label={label}
        className={cn(
          'flex flex-none items-center gap-1 rounded-md px-2 py-1 type-ui text-text-muted outline-none hover:bg-surface-hover hover:text-text-strong focus-visible:ring-2 focus-visible:ring-ring/50 data-[state=open]:bg-surface-hover data-[state=open]:text-text-strong',
          className,
        )}
      >
        {ROLE_LABEL[role]}
        <ChevronDown size={13} className="opacity-70" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-64 bg-surface-panel">
        {(['viewer', 'collaborator'] as const).map((r) => (
          <DropdownMenuItem key={r} onSelect={() => onRole(r)} className="items-start gap-2.5 py-2">
            <span className="mt-0.5 flex size-4 flex-none items-center justify-center text-primary">
              {r === role && <Check size={14} className="text-primary" />}
            </span>
            <span className="min-w-0">
              <span className="block type-ui font-medium text-text-strong">{ROLE_LABEL[r]}</span>
              <span className="block type-meta text-text-muted">{describeRole(r, prompts)}</span>
            </span>
          </DropdownMenuItem>
        ))}
        {onRemove && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onSelect={onRemove} className="pl-8">
              Remove access
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
