import { useCallback, useEffect, useRef, useState } from 'react'

// Minimal shape of the Web Speech API this hook touches. It is absent from
// lib.dom, and @types/dom-speech-recognition is a dependency for two interfaces.
interface SpeechResult {
  isFinal: boolean
  0: { transcript: string }
}
interface SpeechResultList {
  length: number
  [index: number]: SpeechResult
}
interface SpeechEvent {
  resultIndex: number
  results: SpeechResultList
}
interface SpeechErrorEvent {
  error: string
}
interface Recognition {
  continuous: boolean
  interimResults: boolean
  lang: string
  start(): void
  stop(): void
  abort(): void
  onresult: ((e: SpeechEvent) => void) | null
  onerror: ((e: SpeechErrorEvent) => void) | null
  onend: (() => void) | null
}
type RecognitionCtor = new () => Recognition

// An open microphone the reader forgot about is the failure mode worth bounding:
// a session stops here no matter what the page is doing.
const MAX_SESSION_MS = 120_000

function recognitionCtor(): RecognitionCtor | null {
  if (typeof window === 'undefined') return null
  const w = window as unknown as {
    SpeechRecognition?: RecognitionCtor
    webkitSpeechRecognition?: RecognitionCtor
  }
  return w.SpeechRecognition ?? w.webkitSpeechRecognition ?? null
}

/**
 * Browser-side dictation for a plain-textarea composer: recognized speech is
 * appended to the draft, which stays editable until the reader sends it.
 *
 * Recognition runs in the browser — no audio reaches the gateway and no
 * transcription key is involved — so it exists only where the engine does
 * (Chrome, Edge, Safari); `supported` is false elsewhere. Text lands at the END
 * of the draft rather than at the caret, since a caret mid-word is the rarer
 * case and tracking it across an async result would fight the reader's typing.
 */
export function useDictation(value: string, onChange: (next: string) => void) {
  const valueRef = useRef(value)
  const onChangeRef = useRef(onChange)
  const recRef = useRef<Recognition | null>(null)
  const wantRef = useRef(false)
  const capRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const [listening, setListening] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [supported] = useState(() => recognitionCtor() !== null)

  useEffect(() => {
    valueRef.current = value
    onChangeRef.current = onChange
  })

  const stop = useCallback(() => {
    wantRef.current = false
    if (capRef.current) {
      clearTimeout(capRef.current)
      capRef.current = null
    }
    recRef.current?.stop()
    setListening(false)
  }, [])

  const start = useCallback(() => {
    const Ctor = recognitionCtor()
    if (!Ctor || wantRef.current) return

    const rec = new Ctor()
    rec.continuous = true
    rec.interimResults = false
    rec.lang = navigator.language || 'en-US'

    rec.onresult = (e) => {
      let chunk = ''
      for (let i = e.resultIndex; i < e.results.length; i++) {
        const r = e.results[i]
        if (r.isFinal) chunk += r[0].transcript
      }
      const text = chunk.trim()
      if (!text) return
      const base = valueRef.current
      onChangeRef.current(base && !/\s$/.test(base) ? `${base} ${text}` : `${base}${text}`)
    }

    rec.onerror = (e) => {
      // A pause in a sentence raises no-speech, and stop() raises aborted:
      // flagging either would paint the button red for normal dictation.
      if (e.error === 'no-speech' || e.error === 'aborted') return
      wantRef.current = false
      setError(e.error === 'not-allowed' ? 'Microphone access denied' : 'Dictation failed')
      setListening(false)
    }

    rec.onend = () => {
      // Chrome ends a continuous session by itself after a silence, so holding
      // the button on means restarting until the reader or the cap says stop.
      if (!wantRef.current) {
        setListening(false)
        return
      }
      try {
        rec.start()
      } catch {
        wantRef.current = false
        setListening(false)
      }
    }

    recRef.current = rec
    wantRef.current = true
    setError(null)
    try {
      rec.start()
    } catch {
      wantRef.current = false
      setError('Dictation failed')
      return
    }
    setListening(true)
    capRef.current = setTimeout(stop, MAX_SESSION_MS)
  }, [stop])

  const toggle = useCallback(() => {
    if (wantRef.current) stop()
    else start()
  }, [start, stop])

  useEffect(
    () => () => {
      wantRef.current = false
      if (capRef.current) clearTimeout(capRef.current)
      recRef.current?.abort()
    },
    [],
  )

  return { supported, listening, error, toggle }
}
