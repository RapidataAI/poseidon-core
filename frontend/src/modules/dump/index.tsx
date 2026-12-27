import { Upload } from 'lucide-react'
import { defineModule } from '@/modules/types'

// No page: vessels upload over /agent/dump, and the chat notes they leave need their icon.
export default defineModule({
  id: 'dump',
  title: 'File dump',
  routes: [],
  actionIcons: { dump: Upload },
})
