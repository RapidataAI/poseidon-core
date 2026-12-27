import { useChosenLayout } from '@/lib/layout'
import { MinimalLayout } from './MinimalLayout'
import { TideLayout } from './TideLayout'

// GlassLayout is the Glass theme's frame: the layout the reader picked, drawn as frosted islands over
// their wallpaper. Tide stands in for a layout it has no glass for.
export function GlassLayout() {
  return useChosenLayout().id === 'minimal' ? <MinimalLayout glass /> : <TideLayout glass />
}
