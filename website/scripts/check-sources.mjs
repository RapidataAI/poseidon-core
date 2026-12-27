#!/usr/bin/env node
import { execFileSync } from 'node:child_process';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative, resolve } from 'node:path';
import { parse as parseYaml } from 'yaml';

const websiteDir = resolve(import.meta.dirname, '..');
const repoRoot = resolve(websiteDir, '..');
const docsDir = join(websiteDir, 'src', 'content', 'docs');

const tracked = new Set(
  execFileSync('git', ['ls-files'], { cwd: repoRoot, encoding: 'utf8' })
    .split('\n')
    .filter(Boolean),
);

function walk(dir) {
  const out = [];
  for (const name of readdirSync(dir)) {
    const full = join(dir, name);
    const st = statSync(full);
    if (st.isDirectory()) out.push(...walk(full));
    else if (name.endsWith('.md') || name.endsWith('.mdx')) out.push(full);
  }
  return out;
}

function parseSources(content, rel) {
  const match = content.match(/^---\r?\n([\s\S]*?)\r?\n---/);
  if (!match) return [];
  const fm = parseYaml(match[1]);
  if (!fm || fm.sources === undefined) return [];
  if (!Array.isArray(fm.sources)) {
    throw new Error(`${rel}: frontmatter "sources" must be an array`);
  }
  return fm.sources.map((s) => String(s));
}

const errors = [];
const files = walk(docsDir);

for (const file of files) {
  const rel = relative(docsDir, file);
  const content = readFileSync(file, 'utf8');
  let sources;
  try {
    sources = parseSources(content, rel);
  } catch (err) {
    errors.push(err.message);
    continue;
  }
  if (rel !== 'index.mdx' && sources.length === 0) {
    errors.push(`${rel}: missing non-empty sources frontmatter`);
  }
  for (const src of sources) {
    const isDir = src.endsWith('/');
    const ok = isDir
      ? [...tracked].some((p) => p.startsWith(src))
      : tracked.has(src);
    if (!ok) {
      errors.push(`${rel}: source path "${src}" not found in git`);
    }
  }
}

// Verify core GLOSSARY.md terms appear as bold definitions in reference/glossary.mdx
// (excluding thread, which only out-of-tree modules serve).
const outOfTreeGlossaryTerms = new Set(['thread']);
const glossarySrc = readFileSync(join(repoRoot, 'GLOSSARY.md'), 'utf8');
const glossaryDoc = readFileSync(join(docsDir, 'reference', 'glossary.mdx'), 'utf8');
for (const m of glossarySrc.matchAll(/^\*\*([^*]+)\*\*:/gm)) {
  const term = m[1].trim();
  if (outOfTreeGlossaryTerms.has(term.toLowerCase())) continue;
  if (!glossaryDoc.toLowerCase().includes(`**${term.toLowerCase()}**`)) {
    errors.push(`reference/glossary.mdx: missing GLOSSARY.md definition "**${term}**"`);
  }
}

if (errors.length > 0) {
  console.error('Docs source check failed:');
  for (const e of errors) console.error(`  - ${e}`);
  process.exit(1);
}

console.log(`check-sources: OK (${files.length} pages verified)`);
