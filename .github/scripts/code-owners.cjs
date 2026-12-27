'use strict';

const fs = require('node:fs');

// The workflow names them. BOTS: the logins vessels commit as (the GitHub App's bot, older commits'
// machine user); RENOVATE: the Renovate app's login. Unset trusts neither.
const BOTS = (process.env.CODE_OWNERS_BOTS ?? '').split(',').map((b) => b.trim()).filter(Boolean);
const RENOVATE = process.env.CODE_OWNERS_RENOVATE ?? '';
const BUMP_BOT = process.env.CODE_OWNERS_BUMP_BOT ?? '';
const BUMP_BRANCH = process.env.CODE_OWNERS_BUMP_BRANCH ?? '';
const BUMP_FILES = new Set((process.env.CODE_OWNERS_BUMP_FILES ?? '').split(',').map((f) => f.trim()).filter(Boolean));

// GitHub's CODEOWNERS globs, ported from hmarr/codeowners: unlike gitignore, a
// trailing `/*` owns only direct children.
function patternRegExp(pattern) {
  const segs = pattern.split('/');
  if (segs[0] === '') segs.shift();
  else if ((segs.length === 1 || (segs.length === 2 && segs[1] === '')) && segs[0] !== '**') segs.unshift('**');
  if (segs.length > 1 && segs.at(-1) === '') segs[segs.length - 1] = '**';

  const last = segs.length - 1;
  let re = '';
  let needSlash = false;
  segs.forEach((seg, i) => {
    if (seg === '**') {
      if (i === 0 && i === last) re += '.+';
      else if (i === 0) { re += '(?:.+/)?'; needSlash = false; }
      else if (i === last) re += '/.*';
      else { re += '(?:/.+)?'; needSlash = true; }
      return;
    }
    if (needSlash) re += '/';
    needSlash = true;
    if (seg === '*') { re += '[^/]+'; return; }
    re += seg.replace(/[.+^${}()|[\]]/g, '\\$&').replaceAll('*', '[^/]*').replaceAll('?', '[^/]');
    if (i === last) re += '(?:/.*)?';
  });
  return new RegExp(`^${re}$`);
}

function parseCodeowners(text) {
  return text.split('\n').flatMap((raw) => {
    const line = raw.replace(/#.*/, '').trim();
    if (!line) return [];
    if (line.includes('\\')) throw new Error(`escaped CODEOWNERS pattern not supported: ${line}`);
    const [pattern, ...owners] = line.split(/\s+/);
    return [{ re: patternRegExp(pattern), owners: owners.map((o) => o.toLowerCase()) }];
  });
}

function ownersOf(rules, path) {
  return rules.findLast((r) => r.re.test(path))?.owners ?? [];
}

// Each reviewer's standing review, as on GitHub: a comment-only review neither grants nor withdraws one.
function standing(reviews) {
  const latest = new Map();
  for (const r of reviews) {
    if (['APPROVED', 'CHANGES_REQUESTED', 'DISMISSED'].includes(r.state)) {
      latest.set(`@${r.user?.login?.toLowerCase()}`, r.state);
    }
  }
  return latest;
}

// A Renovate PR that Renovate merges itself once CI is green, carrying only its own verified API commits.
function renovateAutomerges({ author, body, commits }) {
  return RENOVATE !== '' && author === RENOVATE && (body ?? '').includes('**Automerge**: Enabled.') && commits.length > 0 &&
    commits.every((c) => c.author?.login === RENOVATE && ['web-flow', RENOVATE].includes(c.committer?.login) &&
      c.commit.verification?.verified);
}

// An upstream-bump PR from BUMP_BOT on BUMP_BRANCH touching only BUMP_FILES passes without an owner.
function upstreamBumpAutomerges({ author, headRef, files }) {
  return BUMP_BOT !== '' && BUMP_BRANCH !== '' && BUMP_FILES.size > 0 &&
    author === BUMP_BOT && headRef === BUMP_BRANCH && files.length > 0 &&
    files.every((f) => BUMP_FILES.has(f.filename) && (!f.previous_filename || BUMP_FILES.has(f.previous_filename)));
}

// Why the PR may not merge yet, or null: every changed path must be owned by the author or approved by
// one of its owners. Team owners never match: the token cannot read team membership.
function refusal({ rules, author, headRef = '', body, commits, totalCommits, files, totalFiles, reviews }) {
  if (files.length < totalFiles) return `${totalFiles} changed files is more than the API lists`;
  const reviewers = standing(reviews);
  const blocking = [...reviewers].filter(([, s]) => s === 'CHANGES_REQUESTED').map(([who]) => who);
  if (blocking.length > 0) return `${blocking.join(', ')} requested changes`;
  if (commits.length >= totalCommits && renovateAutomerges({ author, body, commits })) return null;
  if (upstreamBumpAutomerges({ author, headRef, files })) return null;

  const me = `@${author.toLowerCase()}`;
  const trusted = [author, ...BOTS].map((l) => l.toLowerCase());
  const foreign = commits.length < totalCommits
    ? `${totalCommits} commits is more than the API lists`
    : commits.filter((c) => !trusted.includes(c.author?.login?.toLowerCase()))
      .map((c) => `commit ${c.sha.slice(0, 7)} is by ${c.author?.login ?? c.commit.author.email}`)[0];
  const missing = files
    .flatMap((f) => [f.filename, f.previous_filename].filter(Boolean))
    .map((p) => ({ p, owners: ownersOf(rules, p) }))
    .filter(({ owners }) => owners.length > 0 && !(owners.includes(me) && !foreign) &&
      !owners.some((o) => reviewers.get(o) === 'APPROVED'));
  if (missing.length === 0) return null;
  const list = missing.map(({ p, owners }) =>
    `${p} (${owners.filter((o) => o !== me).join(' or ') || 'nobody but the author'})`);
  const why = foreign && missing.some(({ owners }) => owners.includes(me))
    ? `; ${me}'s own paths count only when every commit is theirs, and ${foreign}` : '';
  return `needs an approval from a code owner of ${list.join(', ')}${why}`;
}

async function run({ github, context, core }) {
  const { owner, repo } = context.repo;
  const pull_number = context.payload.pull_request.number;
  const { data: pr } = await github.rest.pulls.get({ owner, repo, pull_number });

  // A re-run (code-owners-rerun.yml) whose PR has moved on judges a commit this check no longer sits on;
  // the newer head has a run of its own.
  if (pr.head.sha !== context.payload.pull_request.head.sha) {
    core.info(`PR #${pull_number} head moved past ${context.payload.pull_request.head.sha}; the newer run decides.`);
    return;
  }
  const commits = await github.paginate(github.rest.pulls.listCommits, { owner, repo, pull_number, per_page: 100 });
  const files = await github.paginate(github.rest.pulls.listFiles, { owner, repo, pull_number, per_page: 100 });
  const reviews = await github.paginate(github.rest.pulls.listReviews, { owner, repo, pull_number, per_page: 100 });

  // GitHub skips a CODEOWNERS line it cannot parse; this parser might not.
  const { data: { errors } } = await github.rest.repos.codeownersErrors({ owner, repo, ref: pr.base.ref });
  const reason = errors.length > 0
    ? `.github/CODEOWNERS on ${pr.base.ref} has ${errors.length} error(s)`
    : refusal({
      rules: parseCodeowners(fs.readFileSync('.github/CODEOWNERS', 'utf8')),
      author: pr.user.login,
      headRef: pr.head.ref,
      body: pr.body,
      commits,
      totalCommits: pr.commits,
      files,
      totalFiles: pr.changed_files,
      reviews,
    });
  if (reason) core.setFailed(`PR #${pull_number} ${reason}.`);
  else core.info(`PR #${pull_number}: every changed file is owned by its author or approved by a code owner.`);
}

module.exports = run;
Object.assign(module.exports, { patternRegExp, parseCodeowners, ownersOf, refusal });
