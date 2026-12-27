'use strict';

const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
process.env.CODE_OWNERS_BOTS = 'PoseidonBot,acme-poseidon[bot]';
process.env.CODE_OWNERS_RENOVATE = 'acme-renovate[bot]';
process.env.CODE_OWNERS_BUMP_BOT = 'acme-bump[bot]';
process.env.CODE_OWNERS_BUMP_BRANCH = 'chore(deps)/bump-poseidon-core';
process.env.CODE_OWNERS_BUMP_FILES = 'go.mod,go.sum';
const { patternRegExp, parseCodeowners, refusal } = require('./code-owners.cjs');

// Synthetic CODEOWNERS fixture so policy tests stay decoupled from repo module moves.
const rules = parseCodeowners([
  '* @octocat',
  '/gateway/modules/alpha/ @alice @octocat',
  '/frontend/src/modules/alpha/ @alice @octocat',
  '/gateway/modules/beta/ @bob @octocat',
].join('\n'));
const commit = (login, sha = 'abcdef1234') => ({ sha, author: { login }, commit: { author: { email: `${login}@example.com` } } });
const review = (login, state = 'APPROVED') => ({ user: { login }, state });
const decide = (author, paths, extra = {}) => refusal({
  rules,
  author,
  commits: [commit('PoseidonBot')],
  totalCommits: 1,
  files: paths.map((p) => (typeof p === 'string' ? { filename: p } : p)),
  totalFiles: paths.length,
  reviews: [],
  ...extra,
});

test('patterns follow GitHub, not gitignore', () => {
  const cases = [
    ['*', 'a/b/c.go', true],
    ['/gateway/modules/beta/', 'gateway/modules/beta/x/y.go', true],
    ['/gateway/modules/beta/', 'gateway/modules/betax/y.go', false],
    ['/pkg/vesselspec/vessel.go', 'pkg/vesselspec/vessel.go', true],
    ['/pkg/vesselspec/vessel.go', 'pkg/vesselspec/vessel_test.go', false],
    ['/m/000001_init.*', 'm/000001_init.up.sql', true],
    ['/docs/*', 'docs/a.md', true],
    ['/docs/*', 'docs/sub/a.md', false],
    ['apps/', 'x/apps/y.ts', true],
    ['/apps/', 'x/apps/y.ts', false],
    ['**/logs', 'deep/er/logs/a.txt', true],
    ['*.go', 'a/b/c.go', true],
  ];
  for (const [pattern, file, want] of cases) assert.equal(patternRegExp(pattern).test(file), want, `${pattern} vs ${file}`);
});

test('repo CODEOWNERS parses cleanly and every non-wildcard pattern matches a tracked file', (t) => {
  const repoRoot = path.resolve(__dirname, '..', '..');
  const raw = fs.readFileSync(path.join(repoRoot, '.github', 'CODEOWNERS'), 'utf8');
  const realRules = parseCodeowners(raw);
  assert.ok(realRules.length > 0);
  let tracked;
  try {
    tracked = execFileSync('git', ['ls-files'], { cwd: repoRoot, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] })
      .split('\n')
      .filter(Boolean);
  } catch {
    t.skip('not inside a git checkout');
    return;
  }
  for (const rawLine of raw.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    const [pattern] = line.split(/\s+/);
    if (pattern === '*') continue;
    const re = patternRegExp(pattern);
    assert.ok(
      tracked.some((f) => re.test(f)),
      `.github/CODEOWNERS pattern ${pattern} matches no tracked file`,
    );
  }
});

test('a module owner merges inside their module alone', () => {
  assert.equal(decide('alice', ['gateway/modules/alpha/store.go', 'frontend/src/modules/alpha/a.tsx']), null);
});

test('but not core or another module', () => {
  assert.match(decide('alice', ['gateway/modules/alpha/a.go', 'gateway/internal/chat/history.go']),
    /gateway\/internal\/chat\/history.go \(@octocat\)/);
  assert.match(decide('alice', ['gateway/modules/beta/a.go']), /beta\/a.go \(@bob or @octocat\)/);
  assert.match(decide('alice', ['.github/CODEOWNERS']), /CODEOWNERS \(@octocat\)/);
});

test('two people who own none of a path cannot merge it between them', () => {
  assert.match(decide('alice', ['gateway/modules/beta/a.go'], { reviews: [review('carol')] }), /beta/);
  assert.match(decide('alice', ['gateway/modules/beta/a.go'], { reviews: [review('github-actions[bot]')] }), /beta/);
});

test('one approval from an owner of each path clears it', () => {
  assert.equal(decide('alice', ['gateway/modules/beta/a.go'], { reviews: [review('bob')] }), null);
  assert.equal(decide('alice', ['gateway/modules/alpha/a.go', 'gateway/internal/x.go'], { reviews: [review('octocat')] }), null);
});

test('only a reviewer\'s standing review counts', () => {
  const files = ['gateway/internal/x.go'];
  assert.equal(decide('alice', files, { reviews: [review('octocat'), review('octocat', 'COMMENTED')] }), null);
  assert.match(decide('alice', files, { reviews: [review('octocat'), review('octocat', 'DISMISSED')] }), /needs an approval/);
  assert.match(decide('alice', ['gateway/modules/alpha/a.go'], { reviews: [review('octocat', 'CHANGES_REQUESTED')] }),
    /@octocat requested changes/);
  assert.equal(decide('alice', files, { reviews: [review('octocat', 'CHANGES_REQUESTED'), review('octocat')] }), null);
});

test('a rename out of core needs the core owner', () => {
  assert.match(decide('alice', [{ filename: 'gateway/modules/alpha/x.go', previous_filename: 'gateway/internal/x.go' }]),
    /gateway\/internal\/x.go/);
});

test('someone else\'s commit voids the author\'s own ownership', () => {
  assert.equal(decide('alice', ['gateway/modules/alpha/a.go'], { commits: [commit('alice'), commit('PoseidonBot'), commit('acme-poseidon[bot]')], totalCommits: 3 }), null);
  assert.match(decide('alice', ['gateway/modules/alpha/a.go'], { commits: [commit('carol')] }), /is by carol/);
  assert.match(decide('alice', ['gateway/modules/alpha/a.go'], { commits: [{ sha: 'abcdef1', author: null, commit: { author: { email: 'x@example.com' } } }] }), /is by x@example.com/);
  assert.match(decide('octocat', ['gateway/internal/x.go'], { commits: [commit('alice')] }), /nobody but the author/);
});

test('lists the API truncated are never trusted', () => {
  assert.match(decide('alice', ['gateway/modules/alpha/a.go'], { totalCommits: 251 }), /commits/);
  assert.match(decide('octocat', ['a.go'], { totalFiles: 3001 }), /changed files/);
});

test('Renovate merges its own automerge updates, and nothing else', () => {
  const renovate = { ...commit('acme-renovate[bot]'), committer: { login: 'web-flow' } };
  renovate.commit.verification = { verified: true };
  const automerge = { commits: [renovate], body: '🚦 **Automerge**: Enabled.' };
  assert.equal(decide('acme-renovate[bot]', ['go.mod', 'go.sum'], automerge), null);
  assert.match(decide('acme-renovate[bot]', ['go.mod'], { ...automerge, body: '🚦 **Automerge**: Disabled.' }), /go.mod/);
  assert.match(decide('acme-renovate[bot]', ['go.mod'], { ...automerge, commits: [renovate, commit('PoseidonBot')], totalCommits: 2 }), /go.mod/);
  const unsigned = { ...renovate, commit: { ...renovate.commit, verification: { verified: false } } };
  assert.match(decide('acme-renovate[bot]', ['go.mod'], { ...automerge, commits: [unsigned] }), /go.mod/);
});

test('upstream bump bot passes only on its branch and its pin files', () => {
  const bump = { headRef: 'chore(deps)/bump-poseidon-core' };
  const pinFiles = ['go.mod', 'go.sum'];
  assert.equal(decide('acme-bump[bot]', pinFiles, bump), null);
  assert.match(decide('acme-bump[bot]', [...pinFiles, 'module.go'], bump), /module\.go/);
  assert.match(decide('acme-bump[bot]', pinFiles, { headRef: 'feat/other' }), /go\.mod/);
  assert.match(decide('alice', pinFiles, bump), /go\.mod/);
  assert.match(decide('acme-bump[bot]', pinFiles, { ...bump, reviews: [review('octocat', 'CHANGES_REQUESTED')] }), /requested changes/);
});
