import { boolPref } from '@/lib/boolPref'

export const wideChat = boolPref('wideChat', false)

// Tailwind only emits classes it finds spelled out, so both widths stay literal strings.
export function useChatColumn(): string {
  return wideChat.use() ? 'max-w-[1120px]' : 'max-w-[760px]'
}
