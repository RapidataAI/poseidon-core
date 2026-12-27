import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from '@/api/client'
import { qk as core } from '@/api/hooks'
import { optimistic, patch } from '@/lib/optimistic'
import type { Lessons, LessonSharing, MemoryState } from './types'

export type { LessonSharing, MemoryState }

export const qk = {
  memory: ['memory'] as const,
  lessonSharing: ['memory', 'lessons', 'sharing'] as const,
  lessons: ['memory', 'lessons', 'all'] as const,
}

export function useMemory() {
  return useQuery({
    queryKey: qk.memory,
    queryFn: () => request<MemoryState>('/api/memory'),
    retry: false,
  })
}

function memoryWritten(qc: ReturnType<typeof useQueryClient>, m: MemoryState) {
  qc.setQueryData(qk.memory, m)
  void qc.invalidateQueries({ queryKey: core.packRevisions(m.pack) })
}

// useSaveMemoryFile writes one memory file as a new revision; body null deletes it.
export function useSaveMemoryFile() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { path: string; body: string | null }) =>
      request<MemoryState>(`/api/memory/files/${v.path}`, {
        method: v.body === null ? 'DELETE' : 'PUT',
        ...(v.body === null ? {} : { body: { body: v.body } }),
      }),
    onSuccess: (m) => memoryWritten(qc, m),
  })
}

// useRevertMemory makes an earlier revision's files the newest memory again.
export function useRevertMemory() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (rev: number) => request<MemoryState>('/api/memory/revert', { method: 'POST', body: { rev } }),
    onSuccess: (m) => memoryWritten(qc, m),
  })
}

export function useLessonSharing() {
  return useQuery({
    queryKey: qk.lessonSharing,
    queryFn: () => request<LessonSharing>('/api/memory/lessons'),
    retry: false,
  })
}

export function useLessons() {
  return useQuery({ queryKey: qk.lessons, queryFn: () => request<Lessons>('/api/memory/lessons/all'), retry: false })
}

// useSetLessonSharing turns the caller's lesson nominations on or off; the switch flips before the server answers.
export function useSetLessonSharing() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (share: boolean) => request<LessonSharing>('/api/memory/lessons', { method: 'PUT', body: { share } }),
    onMutate: (share) => optimistic(qc, [patch<LessonSharing>(qk.lessonSharing, () => ({ share }))]),
    onError: (_e, _v, undo) => undo?.(),
    onSuccess: (s) => qc.setQueryData(qk.lessonSharing, s),
  })
}

// useDecideLesson promotes a lesson, opening a chat that folds it into the org's packs, or dismisses it.
export function useDecideLesson() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { id: number; verb: 'promote' | 'dismiss' }) =>
      request<{ id: number; chatId?: string }>(`/api/memory/lessons/${v.id}/${v.verb}`, { method: 'POST' }),
    onSettled: () => qc.invalidateQueries({ queryKey: qk.lessons }),
  })
}
