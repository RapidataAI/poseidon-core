import { defineModule } from '@/modules/types'
import { LessonsPanel } from './LessonsPanel'
import { MemoryPanel } from './MemoryPanel'

export default defineModule({
  id: 'memory',
  title: 'Memory',
  routes: [],
  settings: [
    {
      section: 'you',
      id: 'memory',
      title: 'Memory',
      blurb: 'What your agent has saved about you, shared by every session you own. Every change, by a session or by you here, is a revision you can revert.',
      Panel: MemoryPanel,
    },
    {
      section: 'you',
      id: 'memory-lessons',
      title: 'Lessons',
      blurb:
        'Rules agents learned on their own. Once two people’s agents hold one, it is shown to every session that runs a command it is about, and it leaves again on what those agents say of it. Nobody has to approve anything.',
      Panel: LessonsPanel,
    },
  ],
})
