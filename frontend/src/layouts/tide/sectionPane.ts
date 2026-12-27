import { useLocation } from 'react-router-dom'
import { navGroupAt, navGroups, navLocate, useDeniedNavTabs, useHiddenNavTabs, useNavLayout } from '@/lib/navTabs'

// useSectionPaneGroup is the open group the pane lists, or undefined where it draws nothing.
export function useSectionPaneGroup() {
  const { pathname } = useLocation()
  const hidden = useHiddenNavTabs()
  const denied = useDeniedNavTabs()
  const layout = useNavLayout()
  const open = navGroupAt(pathname, undefined, layout)?.id
  const view = navGroups(hidden, navLocate(pathname), layout, denied).find((v) => v.group.id === open)
  return view && view.tabs.length >= 2 ? view : undefined
}
