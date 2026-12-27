import type { Session } from '@/api/types'
import { sessionOverlays } from '@/modules/slots'
import { SlotBoundary } from '@/modules/SlotBoundary'

// SessionOverlayCards renders each overlay's chat card (a run, change set or check to approve)
// for one chat, in contributor order.
export function SessionOverlayCards({ session, chatId, sessionKey }: { session?: Session; chatId: string; sessionKey: string }) {
  if (!session) return null
  const resetKey = `${session.name}:${sessionKey}`
  return sessionOverlays().map(([field, overlay, moduleId]) => {
    const value = session[field]
    const Card = overlay.ChatCard
    return Card && value != null ? (
      <SlotBoundary key={field} moduleId={moduleId ?? String(field)} slot="SessionOverlay" resetKey={resetKey}>
        <Card value={value} session={session} chatId={chatId} sessionKey={sessionKey} />
      </SlotBoundary>
    ) : null
  })
}
