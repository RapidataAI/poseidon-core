import { useMemo, useRef, type CSSProperties, type ReactNode } from 'react'
import { LayoutPartsProvider, useLayoutParts } from '@/lib/layoutParts'
import { cn } from '@/lib/utils'
import { useFrost } from './frost'
import { glassBlur, glassDim, glassOpacity } from './glassLook'
import { useWallpaper, useWallpaperScene } from './wallpaper'

// GlassFrame is a layout's root under the Glass theme: the reader's wallpaper and transparency for its
// islands, and that wallpaper's scene for the terminal. glass.css clears the parts' fills inside the islands.
export function GlassFrame({ className, children }: { className?: string; children: ReactNode }) {
  const wallpaper = useWallpaper()
  const scene = useWallpaperScene()
  const opacity = glassOpacity.use()
  const blur = glassBlur.use()
  const dim = glassDim.use()
  const root = useRef<HTMLDivElement>(null)
  const frost = useFrost(root, wallpaper, blur, dim)
  const outer = useLayoutParts()
  const parts = useMemo(() => ({ ...outer, terminal: scene, glass: true }), [outer, scene])
  const style = {
    '--glass-wallpaper': wallpaper ? `url(${wallpaper})` : undefined,
    '--glass-frost': frost ? `url(${frost})` : undefined,
    '--glass-opacity': `${opacity}%`,
    '--glass-blur': `${blur}px`,
    '--glass-dim': `${dim}%`,
  } as CSSProperties
  return (
    <LayoutPartsProvider value={parts}>
      <div ref={root} className={cn('glass-layout', className)} data-frost={frost ? '' : undefined} style={style}>
        {children}
      </div>
    </LayoutPartsProvider>
  )
}

// GlassIsland frames one part of the row, hidden on a phone like the parts themselves.
export function GlassIsland({ children }: { children: ReactNode }) {
  return <div className="glass-island hidden flex-none md:flex">{children}</div>
}
