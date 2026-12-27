export type GitHubAuthSource = 'oauth' | 'pat' | string

declare module '../../api/types' {
  interface Credentials {
    hasGitHub?: boolean
    githubLogin?: string
    githubSource?: GitHubAuthSource
    githubAppAvailable?: boolean
  }
}
