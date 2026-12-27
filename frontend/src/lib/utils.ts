import { clsx, type ClassValue } from 'clsx'
import { extendTailwindMerge } from 'tailwind-merge'

// The type-* ramp utilities set size and family, so a caller's type-* must replace a primitive's base one.
const twMerge = extendTailwindMerge<'type-ramp'>({
  extend: {
    classGroups: {
      'type-ramp': [{ type: ['display', 'title', 'heading', 'body', 'ui', 'meta', 'label', 'code'] }],
    },
    conflictingClassGroups: {
      'type-ramp': ['font-size', 'font-family'],
      'font-size': ['type-ramp'],
    },
  },
})

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}
