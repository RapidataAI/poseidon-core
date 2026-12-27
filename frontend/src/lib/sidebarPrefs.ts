import { boolPref } from '@/lib/boolPref'

// Opt-in: a chat row's buttons slide out from the left quarter of its title; off, any hover shows them on the right.
export const slideRowActions = boolPref('slideRowActions', false)
