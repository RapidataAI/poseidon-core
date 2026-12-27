import { useEffect, useMemo, useRef, useState } from 'react'
import { ExternalLink, Keyboard, Loader2, Moon } from 'lucide-react'
import type { Chat, Session } from '@/api/types'
import { useWake } from '@/api/hooks'
import { Button } from '@/components/ui/button'
import { terminalHref } from '@/lib/chat'
import { TERMINAL_SCOPE, useKeyCommand } from '@/lib/keymap'
import { useLayoutParts } from '@/lib/layoutParts'
import { cn } from '@/lib/utils'
import { themedHref, useTermBridge } from './terminalBridge'
import { sceneHref, scrollbarWidth, useTerminalScene } from './terminalScenes'
import { word } from '@/lib/wording'

const LOAD_TIMEOUT_MS = 20_000

// TerminalPane is ttyd on this chat's tmux session. The frame exists only while the pod is up: ttyd
// reconnects by itself, and the ingress's 5xx fallback would wake a vessel nobody asked to wake.
// Without a scene, the terminal wears the dashboard's theme.
export function TerminalPane({
  chat,
  session,
  shown = true,
  className,
}: {
  chat: Chat
  session?: Session
  // Whether its tab is the one showing.
  shown?: boolean
  className?: string
}) {
  const wake = useWake()
  const vessel = session?.name ?? chat.vessel
  const up = session?.phase === 'Running' && !!session.ready
  const layoutScene = useLayoutParts().terminal
  const pickedScene = useTerminalScene()
  const scene = layoutScene ?? pickedScene
  // A picked scene brings its wallpaper and window; a layout's draws on the layout's glass.
  const windowed = !!scene && !layoutScene
  const href = up ? terminalHref(chat, session) : undefined
  const src = useMemo(() => href && (scene ? sceneHref(href, scene) : themedHref(href)), [href, scene])
  const ink = scene
    ? { strong: 'text-white/90', body: 'text-white/80', muted: 'text-white/60', faint: 'text-white/40' }
    : { strong: 'text-text-strong', body: 'text-text-body', muted: 'text-text-muted', faint: 'text-text-faint' }
  const [loadedSrc, setLoadedSrc] = useState<string>()
  const [lateSrc, setLateSrc] = useState<string>()
  useEffect(() => {
    if (!src) return
    const t = window.setTimeout(() => setLateSrc(src), LOAD_TIMEOUT_MS)
    return () => window.clearTimeout(t)
  }, [src])
  const late = !!src && lateSrc === src && loadedSrc !== src

  // Showing the terminal hands it the keyboard; once focus leaves, a corner hint (or Enter) takes it back.
  const frameRef = useRef<HTMLIFrameElement>(null)
  const { ready, focused, focus } = useTermBridge(frameRef, src, !scene)
  useEffect(() => {
    if (shown && ready) focus()
  }, [shown, ready, focus])
  useKeyCommand('terminal.enter', focus, shown && ready && !focused)

  return (
    <section
      data-keyscope={TERMINAL_SCOPE}
      className={cn('flex min-h-0 flex-col', windowed ? 'bg-cover bg-center p-2 sm:p-5' : !scene && 'bg-surface-app', className)}
      style={windowed ? { backgroundImage: `url(${scene.wallpaper})` } : undefined}
      aria-label={`Terminal — ${vessel}`}
    >
      <div
        className={cn(
          'flex min-h-0 flex-1 flex-col',
          windowed && 'overflow-hidden rounded-xl border border-white/10 shadow-2xl backdrop-blur-xl backdrop-saturate-150',
        )}
        style={windowed ? { backgroundColor: scene.glass } : undefined}
      >
        {windowed && (
          <div className="flex h-8 flex-none items-center gap-2 px-3.5">
            {scene.dots.map((c) => (
              <span key={c} className="size-3 rounded-full" style={{ backgroundColor: c }} />
            ))}
            <span className={cn('flex-1 truncate pr-14 text-center type-code', ink.faint)}>{vessel}</span>
          </div>
        )}
        {src ? (
          <>
            <div className={cn('relative flex min-h-0 flex-1 flex-col overflow-hidden', windowed ? 'mx-1.5 mb-1.5' : scene ? 'm-2' : 'p-2')}>
              {/* A frame whose colour scheme differs from its page gets an opaque backdrop. */}
              <iframe
                ref={frameRef}
                key={src}
                title={`Terminal — ${vessel}`}
                src={src}
                onLoad={() => setLoadedSrc(src)}
                className={cn('min-h-0 w-full flex-1 border-0', scene ? 'bg-transparent [color-scheme:normal]' : 'bg-surface-app')}
                style={{ width: `calc(100% + ${scrollbarWidth()}px)` }}
                sandbox="allow-scripts allow-same-origin allow-forms"
                allow="clipboard-write"
              />
              {ready && !focused && (
                <button
                  type="button"
                  onClick={focus}
                  className={cn(
                    'absolute right-3 top-3 flex items-center gap-1.5 rounded-full border px-2.5 py-1 type-meta shadow-sm backdrop-blur',
                    scene
                      ? 'border-white/15 bg-black/60 text-white/80 hover:text-white'
                      : 'border-border-hairline bg-surface-card/90 text-text-muted hover:text-text-strong',
                  )}
                >
                  <Keyboard size={12} />
                  <kbd className={cn('rounded border px-1 type-code', scene ? 'border-white/25' : 'border-border-strong')}>⏎</kbd> or click to
                  type
                </button>
              )}
            </div>
            {late && (
              <div
                className={cn(
                  'flex flex-none items-center justify-between gap-3 border-t bg-status-waiting/10 px-4 py-2 type-ui',
                  scene ? 'border-white/10' : 'border-border-hairline',
                  ink.body,
                )}
              >
                <span>The terminal didn’t load here — your sign-in may have expired.</span>
                <a
                  href={href}
                  target="_blank"
                  rel="noreferrer"
                  className={cn('flex flex-none items-center gap-1 font-medium', scene ? 'hover:text-white' : 'hover:text-text-strong')}
                >
                  Open in a new tab <ExternalLink size={12} />
                </a>
              </div>
            )}
          </>
        ) : (
          <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
            {session?.phase === 'Running' || wake.isPending || wake.isSuccess ? (
              <>
                <Loader2 className={cn('size-6 animate-spin', ink.muted)} />
                <h2 className={cn('type-heading', ink.strong)}>Starting the terminal…</h2>
              </>
            ) : (
              <>
                <Moon className={cn('size-6', ink.muted)} />
                <h2 className={cn('type-heading', ink.strong)}>
                  {session?.phase === 'Failed' ? word('terminal.failed') : word('terminal.sleeping')}
                </h2>
                {session?.phase === 'Failed' && session.failureReason && (
                  <p className={cn('max-w-xs type-code', ink.muted)}>{session.failureReason}</p>
                )}
                <p className={cn('max-w-xs type-body', ink.muted)}>{word('terminal.wakeHint')}</p>
                {vessel && <Button onClick={() => wake.mutate(vessel)}>{word('terminal.wake')}</Button>}
              </>
            )}
            {!windowed && <p className={cn('mt-1 type-code', ink.faint)}>{vessel}</p>}
          </div>
        )}
      </div>
    </section>
  )
}
