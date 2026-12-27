import { useEffect } from 'react'
import type { Span, SpanProcessor } from '@opentelemetry/sdk-trace'
import { useUser } from '@/api/hooks'
import { viewerSpanAttributes } from '@/modules/slots'

let current: Record<string, string> = {}

// ViewerSpanProcessor stamps every span it starts with what modules contribute about the signed-in viewer.
export class ViewerSpanProcessor implements SpanProcessor {
  onStart(span: Span) {
    span.setAttributes(current)
  }
  onEnd() {}
  forceFlush() {
    return Promise.resolve()
  }
  shutdown() {
    return Promise.resolve()
  }
}

export function setViewerSpanAttributes(attrs: Record<string, string>) {
  current = attrs
}

// useViewerSpanAttributes keeps the stamped attributes on the signed-in viewer; spans before sign-in carry none.
export function useViewerSpanAttributes() {
  const { data: user } = useUser()
  useEffect(() => {
    setViewerSpanAttributes(user ? viewerSpanAttributes(user) : {})
  }, [user])
}
