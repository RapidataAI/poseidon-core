import type { Layout } from '@/modules/types'
import { GlassLayout } from './GlassLayout'
import { MinimalLayout } from './MinimalLayout'
import { TideLayout } from './TideLayout'

// Core's layouts: Tide (the default), Minimal, that frame stripped to essentials, and Glass, which the
// Glass theme brings to float the picked frame over a wallpaper. A function: a layout file may import lib/layout.
let layouts: Layout[] | undefined

export function coreLayouts(): Layout[] {
  return (layouts ??= [
    {
      id: 'tide',
      label: 'Tide',
      description: 'A nav rail, a compact chat column with what needs you on top, and replies read as prose under a byline.',
      Component: TideLayout,
      default: true,
    },
    {
      id: 'minimal',
      label: 'Minimal',
      description: 'Icons, the chat list and the page. Search and the theme sit behind ⌘K and Settings.',
      Component: MinimalLayout,
    },
    {
      id: 'glass',
      label: 'Glass',
      description: 'The Glass theme\'s frame: the layout you picked, as frosted islands over a wallpaper.',
      Component: GlassLayout,
    },
  ])
}
