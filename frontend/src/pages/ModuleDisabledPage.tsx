// ModuleDisabledPage answers a link into a feature module this deployment switched
// off or that failed gateway boot, instead of bouncing to the chat.
export function ModuleDisabledPage({ title, failed = false }: { title: string; failed?: boolean }) {
  return (
    <div className="scroll h-full overflow-y-auto">
      <div className="mx-auto w-full max-w-3xl px-5 py-16 text-center md:px-16">
        <h1 className="type-title text-text-strong">{title}</h1>
        <p className="mt-2 type-body text-text-faint">
          {failed
            ? 'This module is temporarily unavailable because it failed to start on this gateway.'
            : 'This module is not enabled on this deployment.'}
        </p>
      </div>
    </div>
  )
}
