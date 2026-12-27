import { Component, type ErrorInfo, type ReactNode } from 'react'
import { useLocation } from 'react-router-dom'
import { isChunkLoadError, reloadOncePerMinute } from '@/lib/lazyPage'

export interface SlotBoundaryProps {
  moduleId: string
  slot?: string
  resetKey?: string | number
  fallback?: ReactNode
  children: ReactNode
}

interface SlotBoundaryState {
  failed: boolean
}

// SlotBoundary isolates render failures in a plugin slot so one broken module cannot unmount core UI.
export class SlotBoundary extends Component<SlotBoundaryProps, SlotBoundaryState> {
  state: SlotBoundaryState = { failed: false }

  static getDerivedStateFromError(): SlotBoundaryState {
    return { failed: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    const where = this.props.slot ? ` (${this.props.slot})` : ''
    console.error(`[poseidon] module "${this.props.moduleId}"${where} render failed`, error, info.componentStack)
    if (isChunkLoadError(error)) reloadOncePerMinute()
  }

  componentDidUpdate(prevProps: SlotBoundaryProps) {
    if (this.state.failed && (prevProps.moduleId !== this.props.moduleId || prevProps.resetKey !== this.props.resetKey)) {
      this.setState({ failed: false })
    }
  }

  render() {
    return this.state.failed ? (this.props.fallback ?? null) : this.props.children
  }
}

interface RecoveryBoundaryProps {
  moduleId?: string
  resetKey?: string | number
  title?: string
  children: ReactNode
}

interface RecoveryBoundaryState {
  failed: boolean
  attempt: number
}

// RouteErrorBoundary catches chunk-load and render failures inside the shell so navigation stays alive.
export class RouteErrorBoundary extends Component<RecoveryBoundaryProps, RecoveryBoundaryState> {
  state: RecoveryBoundaryState = { failed: false, attempt: 0 }

  static getDerivedStateFromError(): Partial<RecoveryBoundaryState> {
    return { failed: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    const label = this.props.moduleId ? `module "${this.props.moduleId}" (route)` : 'route'
    console.error(`[poseidon] ${label} render failed`, error, info.componentStack)
    if (isChunkLoadError(error)) reloadOncePerMinute()
  }

  componentDidUpdate(prevProps: RecoveryBoundaryProps) {
    if (this.state.failed && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ failed: false })
    }
  }

  render() {
    if (!this.state.failed) {
      return <div key={this.state.attempt} className="contents">{this.props.children}</div>
    }
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
        <h2 className="type-title text-text-strong">{this.props.title ?? 'This page could not be loaded'}</h2>
        <p className="max-w-md type-body text-text-muted">
          A module or newly deployed asset failed to render. You can retry or reload the dashboard.
        </p>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => this.setState((s) => ({ failed: false, attempt: s.attempt + 1 }))}
            className="rounded-md border border-border-hairline bg-surface-panel px-3 py-1.5 type-ui text-text-strong hover:bg-surface-hover"
          >
            Retry
          </button>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="rounded-md bg-primary px-3 py-1.5 type-ui text-primary-foreground hover:opacity-90"
          >
            Reload
          </button>
        </div>
      </div>
    )
  }
}

// ModuleRouteBoundary resets on actual pathname changes and provides chunk reload + Retry/Reload recovery.
export function ModuleRouteBoundary({ moduleId, title, children }: { moduleId: string; title: string; children: ReactNode }) {
  const { pathname } = useLocation()
  return (
    <RouteErrorBoundary moduleId={moduleId} resetKey={pathname} title={`${title} could not render`}>
      {children}
    </RouteErrorBoundary>
  )
}

// RootErrorBoundary is the last-resort shell boundary so uncaught errors show a reload action instead of a blank page.
export class RootErrorBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('[poseidon] dashboard render failed', error, info.componentStack)
  }

  render() {
    if (!this.state.failed) return this.props.children
    return (
      <div className="flex min-h-screen flex-col items-center justify-center gap-3 bg-surface-canvas px-6 text-center text-text-body">
        <h1 className="type-title text-text-strong">Something went wrong</h1>
        <p className="max-w-md type-body text-text-muted">
          The dashboard hit an unexpected render error. Reload to restore your workspace.
        </p>
        <button
          type="button"
          onClick={() => window.location.reload()}
          className="rounded-md bg-primary px-4 py-2 type-ui text-primary-foreground hover:opacity-90"
        >
          Reload dashboard
        </button>
      </div>
    )
  }
}
