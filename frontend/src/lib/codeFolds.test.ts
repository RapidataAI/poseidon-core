import { describe, expect, it } from 'vitest'
import { functionFolds, kindOf } from './codeFolds'
import type { DiffLang } from './diffShiki'
import type { DiffLine } from './lineDiff'

const added = (src: string): DiffLine[] => src.split('\n').map((text, i) => ({ kind: 'add', text, newNo: i + 1 }))
// Each fold as [signature line, last hidden line], 1-based like an editor.
const folds = (src: string, lang: DiffLang) => functionFolds(added(src), lang).map((f) => [f.at + 1, f.to + 1])

describe('functionFolds', () => {
  it.each<[string, DiffLang, string[], number[][]]>([
    [
      'a Swift class’s methods, leaving the class and its properties open',
      'swift',
      [
        'final class SpokenAnswerTests: XCTestCase {',
        '  private let question = PoseidonQuestionSet.Question(',
        '    question: "Which {sign-in}?", options: [])',
        '',
        '  private func answer(_ said: String, multi: Bool = false) -> PoseidonResponse? {',
        '    var question = question',
        '    return SpokenAnswer.answer(said, to: question)',
        '  }',
        '',
        '  func testNumbers() {',
        '    for said in ["two", "2"] {',
        '      XCTAssertEqual(answer(said), .option(1))',
        '    }',
        '  }',
        '}',
      ],
      [
        [5, 8],
        [10, 14],
      ],
    ],
    [
      'a multi-line signature under its last line',
      'typescript',
      ['export async function load(', '  id: string,', '): Promise<void> {', '  const a = 1', '  await a', '}'],
      [[3, 6]],
    ],
    [
      'a C# method whose brace sits on its own line',
      'csharp',
      ['public class Foo', '{', '    public int Bar(int x)', '    {', '        var y = x;', '        return y;', '    }', '}'],
      [[4, 7]],
    ],
    ['each test in an open describe', 'tsx', ["describe('x', () => {", "  it('a', () => {", '    expect(1).toBe(1)', '    expect(2).toBe(2)', '  })', '})'], [[2, 5]]],
    ['past braces in strings and comments', 'go', ['func main() {', '  s := "}"', '  // }', '  /* { */', '  fmt.Println(s)', '}'], [[1, 6]]],
    [
      'Python defs by indentation, not the blank lines after',
      'python',
      ['class A:', '    def f(self,', '          x):', '        """doc', 'still doc"""', '        return x', '', '    def g(self):', '        pass', '        pass', '', 'y = 1'],
      [
        [3, 6],
        [8, 10],
      ],
    ],
    ['nothing in a language without functions', 'yaml', ['a:', '  b: 1', '  c: 2', '  d: 3'], []],
    ['nothing in an unbalanced hunk', 'swift', ['    return x', '  }', '  func f() {', '    a()'], []],
  ])('folds %s', (_, lang, src, want) => {
    expect(folds(src.join('\n'), lang)).toEqual(want)
  })
})

describe('kindOf', () => {
  it.each([
    ['private func answer(_ s: String) -> PoseidonResponse?', 'fn'],
    ['var body: some View', 'fn'],
    ['const f = async () =>', 'fn'],
    ['public static void main(String[] args)', 'fn'],
    ['impl<T> Foo for Bar<T>', 'container'],
    ['export default class X extends Y', 'container'],
    ['if (x)', 'other'],
    ['const x =', 'other'],
    ['return', 'other'],
    ['type Server struct', 'other'],
  ])('%s → %s', (header, kind) => {
    expect(kindOf(header)).toBe(kind)
  })
})
