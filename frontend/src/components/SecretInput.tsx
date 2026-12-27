import { useState } from 'react'
import { Eye, EyeOff } from 'lucide-react'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

// SecretInput is a value field, hidden until its eye is pressed.
export function SecretInput({ className, ...props }: Omit<React.ComponentProps<typeof Input>, 'type'>) {
  const [show, setShow] = useState(false)
  return (
    <div className="relative min-w-0 flex-1">
      <Input {...props} type={show ? 'text' : 'password'} autoComplete="off" spellCheck={false} className={cn('pr-8 type-code', className)} />
      <button
        type="button"
        aria-label={show ? 'Hide value' : 'Show value'}
        onClick={() => setShow(!show)}
        className="absolute top-1/2 right-2 -translate-y-1/2 text-text-faint hover:text-text-body"
      >
        {show ? <EyeOff size={14} /> : <Eye size={14} />}
      </button>
    </div>
  )
}
