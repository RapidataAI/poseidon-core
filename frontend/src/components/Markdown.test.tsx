import { describe, expect, it } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { ImageSrcContext } from '@/lib/markdownImages'
import { Markdown } from './Markdown'

const md = (text: string) =>
  render(
    <MemoryRouter>
      <Markdown>{text}</Markdown>
    </MemoryRouter>,
  )

describe('markdown math', () => {
  it('renders the class names katex.min.css styles', () => {
    const { container } = md('$$\nE = mc^2 \\tag{1}\n$$')
    expect(container.querySelector('.katex-display .katex-tag')).not.toBeNull()
  })

  it('preserves hljs and language classes on fenced code blocks', () => {
    const { container } = md('```ts\nconst x = 1\n```')
    const code = container.querySelector('pre code')
    expect(code).not.toBeNull()
    expect(code).toHaveClass('type-code', 'hljs', 'language-ts')
  })
})

describe('markdown images', () => {
  it('opens a clicked image in the viewer, paging through the block', () => {
    md('![first](https://x.test/a.png)\n\n![second](https://x.test/b.png)')
    fireEvent.click(screen.getByRole('button', { name: 'Expand image: second' }))
    const viewer = screen.getByRole('dialog', { name: 'Image viewer' })
    expect(within(viewer).getByRole('img')).toHaveAttribute('src', 'https://x.test/b.png')
    expect(within(viewer).getByText('2 / 2')).toBeInTheDocument()
    fireEvent.click(within(viewer).getByRole('button', { name: 'Next image' }))
    expect(within(viewer).getByRole('img')).toHaveAttribute('src', 'https://x.test/a.png')
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('opens a clicked image with no box around it, which would collapse an SVG that has only a viewBox', () => {
    md('![diagram](https://x.test/d.svg)')
    const img = screen.getByRole('img', { name: 'diagram' })
    expect(img.parentElement?.tagName).toBe('P')
    fireEvent.click(img)
    expect(within(screen.getByRole('dialog', { name: 'Image viewer' })).getByRole('img')).toHaveAttribute('src', 'https://x.test/d.svg')
  })

  it('renders an HTML <img> as an image that opens in the viewer', () => {
    md('Before:\n\n<img width="320" height="90" alt="drag" src="https://x.test/d.png" onerror="alert(1)">\n\nAfter.')
    expect(screen.queryByText(/<img/)).toBeNull()
    const img = screen.getByRole('img', { name: 'drag' })
    expect(img).toHaveAttribute('width', '320')
    expect(img).not.toHaveAttribute('onerror')
    fireEvent.click(screen.getByRole('button', { name: 'Expand image: drag' }))
    expect(within(screen.getByRole('dialog', { name: 'Image viewer' })).getByRole('img')).toHaveAttribute('src', 'https://x.test/d.png')
  })

  it('drops a script URL in either form', () => {
    md('![a](javascript:alert(1))\n\n<img alt="b" src="javascript:alert(1)">')
    for (const img of screen.getAllByRole('img')) expect(img.getAttribute('src') ?? '').not.toMatch(/javascript/i)
  })

  it('loads an image through the resolver around it, and shows that in the viewer', () => {
    render(
      <MemoryRouter>
        <ImageSrcContext.Provider value={(src) => (src.includes('private') ? `/proxy?src=${encodeURIComponent(src)}` : undefined)}>
          <Markdown>{'![p](https://x.test/private.png) ![o](https://x.test/open.png)'}</Markdown>
        </ImageSrcContext.Provider>
      </MemoryRouter>,
    )
    expect(screen.getByRole('img', { name: 'o' })).toHaveAttribute('src', 'https://x.test/open.png')
    expect(screen.getByRole('img', { name: 'p' })).toHaveAttribute('src', '/proxy?src=https%3A%2F%2Fx.test%2Fprivate.png')
    fireEvent.click(screen.getByRole('button', { name: 'Expand image: p' }))
    expect(within(screen.getByRole('dialog', { name: 'Image viewer' })).getByRole('img').getAttribute('src')).toMatch(/\/proxy\?src=/)
  })

  it('loads a rerouted image from its own src once the reroute fails', () => {
    render(
      <MemoryRouter>
        <ImageSrcContext.Provider value={(src) => `/proxy?src=${encodeURIComponent(src)}`}>
          <Markdown>{'![p](https://x.test/p.png)'}</Markdown>
        </ImageSrcContext.Provider>
      </MemoryRouter>,
    )
    const img = screen.getByRole('img', { name: 'p' })
    expect(img).toHaveAttribute('src', '/proxy?src=https%3A%2F%2Fx.test%2Fp.png')
    fireEvent.error(img)
    expect(img).toHaveAttribute('src', 'https://x.test/p.png')
    fireEvent.error(img)
    expect(img).toHaveAttribute('src', 'https://x.test/p.png')
  })

  it('keeps an HTML image\'s author-set height unless a width scales it, reading px sizes', () => {
    md('<img alt="tall" height="120" src="https://x.test/t.png"> <img alt="wide" width="300px" height="90" src="https://x.test/w.png">')
    const tall = screen.getByRole('img', { name: 'tall' })
    const wide = screen.getByRole('img', { name: 'wide' })
    expect(tall).toHaveAttribute('height', '120')
    expect(wide).toHaveAttribute('width', '300')
    expect(tall.className.split(' ')).not.toContain('h-auto')
    expect(wide.className.split(' ')).toContain('[&[width]]:h-auto')
  })

  it('leaves an image inside a link to the link', () => {
    md('[![badge](https://x.test/b.svg)](https://x.test/)')
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.getByRole('link')).toContainElement(screen.getByRole('img'))
  })

  it('keeps a table image and a link as the same nodes across a re-render', () => {
    const text = '| Before |\n| --- |\n| ![b](https://x.test/b.png) |\n\n[s](https://x.test/s)'
    const { rerender } = md(text)
    const img = screen.getByRole('img')
    const link = screen.getByRole('link')
    rerender(
      <MemoryRouter>
        <Markdown>{text}</Markdown>
      </MemoryRouter>,
    )
    expect(screen.getByRole('img')).toBe(img)
    expect(screen.getByRole('link')).toBe(link)
    expect(link).not.toHaveAttribute('node')
  })
})

describe('markdown links', () => {
  it('renders stripped schemes like file:// as plain text instead of a dead link', () => {
    md('See [notes.md](file:///data/workspace/notes.md) and [docs](https://example.com/docs).')
    expect(screen.getByText(/notes\.md/)).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'notes.md' })).toBeNull()
    expect(screen.getByRole('link', { name: 'docs' })).toHaveAttribute('href', 'https://example.com/docs')
  })
})

describe('markdown visualization previews', () => {
  const page = '/dump/person@example.com/prototypes/stopping/index.html'
  it.each([
    { href: page, enabled: true, title: 'Poseidon visualization', preview: true },
    { href: page, enabled: false, title: 'Poseidon visualization', preview: false },
    { href: page, enabled: true, title: 'Ordinary link', preview: false },
    { href: 'https://example.com' + page, enabled: true, title: 'Poseidon visualization', preview: false },
    { href: '/dump/_grant/token/person@example.com/index.html', enabled: true, title: 'Poseidon visualization', preview: false },
  ])('handles $href with preview enabled=$enabled and title=$title', ({ href, enabled, title, preview }) => {
    render(<Markdown visualizations={enabled}>{`[Stopping map](${href} "${title}")`}</Markdown>)
    expect(screen.getByRole('link', { name: 'Stopping map' })).toHaveAttribute('href', href)
    expect(screen.queryByTitle('Stopping map')).not.toBeInTheDocument()
    const toggle = screen.queryByRole('button', { name: 'Show preview: Stopping map' })
    if (!preview) {
      expect(toggle).not.toBeInTheDocument()
      return
    }
    expect(toggle).toBeInTheDocument()
    fireEvent.click(toggle!)
    const frame = screen.getByTitle('Stopping map')
    expect(frame).toHaveAttribute('src', page)
    expect(frame).toHaveAttribute('sandbox', 'allow-scripts')
    fireEvent.click(screen.getByRole('button', { name: 'Hide preview: Stopping map' }))
    expect(frame).not.toBeInTheDocument()
  })
})
