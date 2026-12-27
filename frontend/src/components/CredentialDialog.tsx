import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { CredentialsPanel } from '@/components/CredentialsPanel'

// CredentialDialog surfaces the credential slots in a modal — opened when a
// session-create returns 428 missing_credentials, with the needed provider
// highlighted. Saving invalidates the credentials query so callers can retry.
export function CredentialDialog({
  open,
  onOpenChange,
  highlight,
}: {
  open: boolean
  onOpenChange: (v: boolean) => void
  highlight?: string
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-[480px]">
        <DialogHeader>
          <DialogTitle>Register a credential</DialogTitle>
          <DialogDescription>
            Your key is stored per-user and mounted only into your own sessions. Save it, then try again.
          </DialogDescription>
        </DialogHeader>
        <CredentialsPanel highlight={highlight} />
      </DialogContent>
    </Dialog>
  )
}
