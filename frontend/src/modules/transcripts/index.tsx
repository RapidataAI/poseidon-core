import { ArchiveRestore } from 'lucide-react'
import { defineModule } from '@/modules/types'
import { useGoneAgent, useRestoreAction } from './api'
import { RestoreChatCard, RestoreChatSection } from './RestoreChatCard'

// No page: vessels archive their transcripts over /agent/transcripts; a gone chat offers a restore.
export default defineModule({
  id: 'transcripts',
  title: 'Transcripts',
  routes: [],
  actionIcons: { transcripts: ArchiveRestore },
  ChatCard: RestoreChatCard,
  ChatDrawerSection: RestoreChatSection,
  useGoneChatAction: useRestoreAction,
  useGoneChatAgent: useGoneAgent,
})
