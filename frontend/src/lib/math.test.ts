import { describe, expect, it } from 'vitest'
import { normalizeMathDelimiters as norm } from './math'

describe('normalizeMathDelimiters', () => {
  it.each([
    ['Sum:\n$$\\sum_i x_i$$\nafter', 'Sum:\n$$\n\\sum_i x_i\n$$\nafter'],
    ['> $$ x = \\$5 $$', '> $$\n> x = \\$5\n> $$'],
    ['- item\n\n  $$x$$', '- item\n\n  $$\n  x\n  $$'],
    ...['a $$x$$ b', '$$a$$ and $$b$$', 'run `f` $$x$$', '$$x$$ `f`', '```\n$$x$$\n```'].map((t) => [t, t]),
    ['$$\na \\\\[6pt] b\n$$\n\nThen \\[ y \\] and \\(z\\).', '$$\na \\\\[6pt] b\n$$\n\nThen \n$$\ny\n$$\n and $$z$$.'],
  ])('displays a line of only $$..$$, else leaves it inline: %j', (text, want) => {
    expect(norm(text)).toBe(want)
  })
})
