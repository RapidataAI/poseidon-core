import { Button } from '@/components/ui/button'

export function Trigger({ label = 'Open' }: { label?: string }) {
  return (
    <div className="flex justify-center p-10">
      <Button variant="outline">{label}</Button>
    </div>
  )
}

