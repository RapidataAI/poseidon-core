import { ShieldOff } from 'lucide-react'
import { Button } from '@/components/ui/button'

// NoAccessPage replaces the dashboard when the signed-in person holds no platform role: no role binding names
// them or their groups, and Helm does not list them as an admin.
export function NoAccessPage({ email }: { email?: string }) {
  return (
    <main className="flex min-h-dvh items-center justify-center bg-surface-app p-4 text-text-body">
      <div className="flex w-full max-w-md flex-col items-center gap-3 rounded-xl border border-border-hairline bg-surface-panel p-6 text-center">
        <ShieldOff size={28} className="text-text-muted" />
        <h1 className="type-title text-text-strong">You don&apos;t have access</h1>
        <p className="type-body">
          {email ? (
            <>
              <span className="font-medium text-text-strong">{email}</span> does not have a role in Poseidon.
            </>
          ) : (
            'Your account does not have a role in Poseidon.'
          )}{' '}
          Ask an admin to grant you access.
        </p>
        <form method="post" action="/auth/logout" className="pt-1">
          <Button type="submit" variant="outline">
            Sign out
          </Button>
        </form>
      </div>
    </main>
  )
}
