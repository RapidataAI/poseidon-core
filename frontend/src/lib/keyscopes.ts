// The data-keyscope of each pane. Kept out of keymap.ts, which loads the modules: a module's keymap
// that imported a scope from there would read undefined and bind the key everywhere.
export const MESSAGES_SCOPE = 'messages'
export const LIST_SCOPE = 'list'
export const TERMINAL_SCOPE = 'terminal'
export const DIFF_SCOPE = 'diff'
export const SNAPSHOTS_SCOPE = 'snapshots'
