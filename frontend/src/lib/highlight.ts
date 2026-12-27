import type { LanguageFn } from 'highlight.js'
import bash from 'highlight.js/lib/languages/bash'
import csharp from 'highlight.js/lib/languages/csharp'
import css from 'highlight.js/lib/languages/css'
import diff from 'highlight.js/lib/languages/diff'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import go from 'highlight.js/lib/languages/go'
import ini from 'highlight.js/lib/languages/ini'
import json from 'highlight.js/lib/languages/json'
import markdown from 'highlight.js/lib/languages/markdown'
import protobuf from 'highlight.js/lib/languages/protobuf'
import python from 'highlight.js/lib/languages/python'
import rust from 'highlight.js/lib/languages/rust'
import sql from 'highlight.js/lib/languages/sql'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'

// The languages a vessel actually emits, and nothing else: the full
// highlight.js `common` bundle is ~40 grammars, most of which no agent here
// will ever produce. Anything unlisted falls through to an unhighlighted block
// rather than a wrong guess.
export const CODE_LANGUAGES: Record<string, LanguageFn> = {
  bash,
  csharp,
  css,
  diff,
  dockerfile,
  go,
  ini,
  json,
  markdown,
  protobuf,
  python,
  rust,
  sql,
  typescript,
  xml,
  yaml,
}

// Fence labels agents write that don't match a grammar's canonical name.
// highlight.js carries its own aliases (`ts`, `js`, `sh`, `yml`, `cs`, …); these
// are the ones it doesn't.
export const CODE_ALIASES: Record<string, string[]> = {
  bash: ['shell', 'console', 'zsh'],
  csharp: ['c#', 'dotnet'],
  // highlight.js ships no HCL grammar; `ini` gets the comments, strings and
  // `key = value` lines right, which is most of a Terragrunt unit.
  ini: ['toml', 'hcl', 'terraform', 'tf', 'tofu'],
  typescript: ['tsx', 'jsx', 'javascript', 'js'],
  xml: ['html', 'svg'],
  yaml: ['yml', 'k8s', 'kustomize'],
}

export const HIGHLIGHT_OPTIONS = {
  languages: CODE_LANGUAGES,
  aliases: CODE_ALIASES,
  // Never auto-detect. A fence with no language is far more often prose, a
  // stack trace or a log line than code, and a bad guess colours it wrong.
  detect: false,
}
