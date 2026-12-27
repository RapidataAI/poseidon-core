import { useCredentials } from '@/api/hooks'
import { defineModule } from '@/modules/types'
import { GitHubCredentialSlot } from './GitHubCredentialSlot'
import './types'

function useGitHubAttention(): boolean {
  const { data: creds } = useCredentials()
  return !!creds && !!creds.githubAppAvailable && !creds.hasGitHub
}

export default defineModule({
  id: 'github',
  title: 'GitHub',
  routes: [],
  credentials: [
    {
      id: 'github',
      order: 100,
      kind: 'account',
      tabLabel: 'GitHub',
      callbackParam: 'github',
      errors: ['github_not_connected', 'vcs_not_connected'],
      Slot: GitHubCredentialSlot,
      useAttention: useGitHubAttention,
    },
  ],
})
