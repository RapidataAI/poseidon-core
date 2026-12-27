import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { MicButton } from './MicButton'

interface FakeRecognition {
  continuous: boolean
  interimResults: boolean
  lang: string
  started: number
  stopped: number
  onresult: ((e: unknown) => void) | null
  onerror: ((e: { error: string }) => void) | null
  onend: (() => void) | null
  start(): void
  stop(): void
  abort(): void
}

let last: FakeRecognition | null = null

// A constructor function rather than a class: the fake has to hand the test the
// instance the hook built, and a class would alias `this` out of the body.
function Recognition() {
  const rec: FakeRecognition = {
    continuous: false,
    interimResults: false,
    lang: '',
    started: 0,
    stopped: 0,
    onresult: null,
    onerror: null,
    onend: null,
    start: () => void rec.started++,
    stop: () => void rec.stopped++,
    abort: () => {},
  }
  last = rec
  return rec
}

function install() {
  ;(window as unknown as { SpeechRecognition?: unknown }).SpeechRecognition = Recognition
}

function finalResult(transcript: string) {
  return { resultIndex: 0, results: { length: 1, 0: { isFinal: true, 0: { transcript } } } }
}

afterEach(() => {
  delete (window as unknown as { SpeechRecognition?: unknown }).SpeechRecognition
  last = null
})

describe('MicButton', () => {
  it('renders nothing where the browser has no speech engine', () => {
    render(<MicButton value="" onChange={() => {}} />)
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it('appends recognized speech to the draft with a separating space', () => {
    install()
    const onChange = vi.fn()
    render(<MicButton value="ship it" onChange={onChange} />)

    act(() => screen.getByLabelText('Dictate').click())
    act(() => last?.onresult?.(finalResult('to staging')))

    expect(onChange).toHaveBeenCalledWith('ship it to staging')
  })

  it('restarts the engine while the reader has not stopped, and not after', () => {
    install()
    render(<MicButton value="" onChange={() => {}} />)

    act(() => screen.getByLabelText('Dictate').click())
    act(() => last?.onend?.())
    expect(last?.started).toBe(2)

    act(() => screen.getByLabelText('Stop dictation').click())
    act(() => last?.onend?.())
    expect(last?.started).toBe(2)
    expect(screen.getByLabelText('Dictate')).toBeInTheDocument()
  })

  it('surfaces a denied microphone and leaves a silence alone', () => {
    install()
    render(<MicButton value="" onChange={() => {}} />)

    act(() => screen.getByLabelText('Dictate').click())
    act(() => last?.onerror?.({ error: 'no-speech' }))
    expect(screen.getByLabelText('Stop dictation')).toBeInTheDocument()

    act(() => last?.onerror?.({ error: 'not-allowed' }))
    expect(screen.getByTitle('Microphone access denied')).toBeInTheDocument()
  })
})
