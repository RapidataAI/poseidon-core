import './diffRows.css'

// A diff row's classes from diffRows.css. A row is tinted once: whole in unified, per half side by side.
export const DIFF_TINT = { same: '', add: 'diff-tint-add', del: 'diff-tint-del' }
export const DIFF_BAR = { same: '', add: 'diff-bar-add', del: 'diff-bar-del' }
export const DIFF_NO_TONE = { same: 'text-text-faint', add: 'text-status-done', del: 'text-status-failed' }
