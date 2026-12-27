import { useEffect, useState } from 'react'

// useDebounced returns value only after it has stopped changing for delay ms.
// For a search box in front of a server-side query: every keystroke would
// otherwise be its own request.
export function useDebounced<T>(value: T, delay = 250): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setSettled(value), delay)
    return () => clearTimeout(t)
  }, [value, delay])
  return settled
}
