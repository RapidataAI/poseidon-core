import { useEffect, useRef } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { flash, useKeyCommand } from '@/lib/keymap'
import { navGroups, useDeniedNavTabs, useHiddenNavTabs, useNavLayout, type NavGroupId } from '@/lib/navTabs'

// GlobalKeys handles the commands no page owns: going to a group (Chats: back to the last chat open),
// history, and copying the link when no message is under the cursor.
export function GlobalKeys() {
  const navigate = useNavigate()
  const { pathname, search } = useLocation()
  const hidden = useHiddenNavTabs()
  const denied = useDeniedNavTabs()
  const layout = useNavLayout()
  const lastChat = useRef('/')
  useEffect(() => {
    if (pathname.startsWith('/chat/')) lastChat.current = pathname + search
  }, [pathname, search])
  const go = (group: NavGroupId) => () => {
    const landing = navGroups(hidden, undefined, layout, denied).find((v) => v.group.id === group)?.tabs[0]
    if (!landing) return false
    navigate(landing.path)
  }
  useKeyCommand('goto.chat', () => {
    navigate(lastChat.current)
  })
  useKeyCommand('goto.inbox', go('inbox'))
  useKeyCommand('goto.group', (arg) => (typeof arg === 'string' ? go(arg)() : false))
  useKeyCommand('goto.settings', () => {
    navigate('/settings')
  })
  useKeyCommand('history.back', () => {
    navigate(-1)
  })
  useKeyCommand('history.forward', () => {
    navigate(1)
  })
  useKeyCommand('copy', () => {
    if (document.activeElement?.closest('[data-cursor]')) return false
    void navigator.clipboard?.writeText(window.location.href).then(() => flash('Copied the link to this page'))
  })
  return null
}
