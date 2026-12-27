#!/usr/bin/env node
// Poseidon browser-verification recording server.
//
// Serves the WebM clips Playwright records during headless browser
// verification (see the recordVideo config libexec/browser-mcp writes for
// playwright-mcp) so a PR opened by the vessel can link to a click-through
// video of the agent exercising its own change — the same idea as Cursor's
// verification videos, scoped to what fits our architecture (browser-only,
// hosted on the vessel for the review window rather than in object storage).
//
// Privacy model (matches the requester's "long unguessable URL" choice, not
// auth): the exposure sits on a no-SSO subdomain, so every path is gated by an
// unguessable token. A request whose first path segment isn't the token gets a
// bare 404 that reveals nothing. There is deliberately no auth beyond the
// token — GitHub/external reviewers carry no Google SSO cookie.
//
// Availability is best-effort by design: the vessel idle-sleeps during the
// review window and is only woken by review webhooks, so this endpoint is up
// whenever the pod is awake and 404s while it sleeps. The clips themselves live
// on the PVC and survive sleep/wake; only the serving process is transient.
//
// Inputs (all from env, set by libexec/browser-mcp):
//   POSEIDON_RECORDING_PORT   - TCP port to listen on (pod netns). Must match
//                               the "recording" exposure in the browser module's manifest.
//   POSEIDON_RECORDING_DIR    - directory Playwright writes *.webm clips into.
//   POSEIDON_RECORDING_TOKEN  - unguessable path segment gating every route.
//   POSEIDON_RECORDING_FFMPEG - optional ffmpeg binary for PNG thumbnails
//                               (Playwright's bundled build). Thumbnails are
//                               skipped cleanly when unset/unusable.
//   POSEIDON_RECORDING_CACHE  - optional dir for generated thumbnails.

import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { execFile } from 'node:child_process';

const PORT = parseInt(process.env.POSEIDON_RECORDING_PORT || '8930', 10);
const CLIP_DIR = process.env.POSEIDON_RECORDING_DIR || '';
const TOKEN = process.env.POSEIDON_RECORDING_TOKEN || '';
const FFMPEG = process.env.POSEIDON_RECORDING_FFMPEG || '';
const CACHE_DIR = process.env.POSEIDON_RECORDING_CACHE || (CLIP_DIR ? path.join(CLIP_DIR, '.thumbs') : '');

if (!CLIP_DIR || !TOKEN) {
  console.error('recording-server: POSEIDON_RECORDING_DIR and POSEIDON_RECORDING_TOKEN are required');
  process.exit(1);
}

// A truncated-token guess must not pass; compare full bytes in constant time.
function tokenMatches(candidate) {
  const a = Buffer.from(candidate);
  const b = Buffer.from(TOKEN);
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}

// Only ever resolve names that live directly inside CLIP_DIR — never follow a
// caller-supplied path out of it.
function safeClipPath(name) {
  if (!name || name.includes('/') || name.includes('\\') || name.startsWith('.')) return null;
  if (!name.endsWith('.webm')) return null;
  const p = path.join(CLIP_DIR, name);
  if (path.dirname(p) !== path.resolve(CLIP_DIR)) return null;
  return p;
}

function listClips() {
  let entries;
  try {
    entries = fs.readdirSync(CLIP_DIR);
  } catch {
    return [];
  }
  return entries
    .filter((f) => f.endsWith('.webm'))
    .map((f) => {
      const st = fs.statSync(path.join(CLIP_DIR, f));
      return { name: f, size: st.size, mtimeMs: st.mtimeMs };
    })
    // Skip zero-byte clips: an in-progress recording appears only as its
    // finalized file, but guard anyway so a half-written clip never renders.
    .filter((c) => c.size > 0)
    .sort((a, b) => b.mtimeMs - a.mtimeMs);
}

// Clips run to hundreds of MB and the PVC starts at 4 GiB, so keep the folder
// under a size and age cap; the newest clip stays because PR bodies embed latest.png.
const MAX_CLIP_AGE_MS = 7 * 24 * 3600 * 1000;
const MAX_CLIPS_BYTES = 1024 ** 3;
const IN_PROGRESS_MS = 10 * 60 * 1000;
const SWEEP_EVERY_MS = 10 * 60 * 1000;

function deleteExpiredClips(now = Date.now()) {
  let total = 0;
  listClips().forEach((c, i) => {
    total += c.size;
    const age = now - c.mtimeMs;
    if (i === 0 || age < IN_PROGRESS_MS) return;
    if (age <= MAX_CLIP_AGE_MS && total <= MAX_CLIPS_BYTES) return;
    try {
      fs.unlinkSync(path.join(CLIP_DIR, c.name));
      total -= c.size;
      console.log(`recording-server: deleted ${c.name} (${c.size} bytes, ${Math.round(age / 3600000)}h old)`);
    } catch (err) {
      console.error(`recording-server: could not delete ${c.name}: ${err.message}`);
    }
  });
  let thumbs = [];
  try {
    thumbs = fs.readdirSync(CACHE_DIR);
  } catch { /* no cache yet */ }
  for (const t of thumbs) {
    const fp = path.join(CACHE_DIR, t);
    try {
      if (now - fs.statSync(fp).mtimeMs > MAX_CLIP_AGE_MS) fs.unlinkSync(fp);
    } catch { /* raced with a regeneration */ }
  }
}

// Extract a PNG poster frame from a clip, cached by name+mtime. Playwright's
// bundled ffmpeg is a stripped build: it can encode PNG but NOT mjpeg/h264, so
// thumbnails are PNG and there is no MP4 transcode. Returns a path or null.
function thumbnailFor(clip) {
  if (!FFMPEG) return Promise.resolve(null);
  return new Promise((resolve) => {
    let clipStat;
    try {
      clipStat = fs.statSync(path.join(CLIP_DIR, clip));
    } catch {
      return resolve(null);
    }
    const key = crypto.createHash('sha1').update(`${clip}:${clipStat.mtimeMs}`).digest('hex');
    const out = path.join(CACHE_DIR, `${key}.png`);
    if (fs.existsSync(out) && fs.statSync(out).size > 0) return resolve(out);
    try {
      fs.mkdirSync(CACHE_DIR, { recursive: true });
    } catch { /* fall through; ffmpeg will fail and we return null */ }
    // Seek 0.5s in so the poster isn't the initial blank paint.
    execFile(
      FFMPEG,
      ['-y', '-ss', '0.5', '-i', path.join(CLIP_DIR, clip), '-vframes', '1',
       '-vf', 'scale=800:-1', '-c:v', 'png', '-update', '1', out],
      { timeout: 15000 },
      (err) => {
        if (err || !fs.existsSync(out) || fs.statSync(out).size === 0) return resolve(null);
        resolve(out);
      },
    );
  });
}

function notFound(res) {
  res.writeHead(404, { 'content-type': 'text/plain' });
  res.end('not found');
}

function serveFile(req, res, filePath, contentType) {
  let st;
  try {
    st = fs.statSync(filePath);
  } catch {
    return notFound(res);
  }
  const range = req.headers.range;
  const baseHeaders = {
    'content-type': contentType,
    'accept-ranges': 'bytes',
    'cache-control': 'no-cache',
  };
  // Range support so the browser's <video> can seek without downloading the
  // whole clip first.
  if (range) {
    const m = /^bytes=(\d*)-(\d*)$/.exec(range);
    if (m) {
      let start = m[1] ? parseInt(m[1], 10) : 0;
      let end = m[2] ? parseInt(m[2], 10) : st.size - 1;
      if (Number.isNaN(start) || Number.isNaN(end) || start > end || end >= st.size) {
        res.writeHead(416, { 'content-range': `bytes */${st.size}` });
        return res.end();
      }
      res.writeHead(206, {
        ...baseHeaders,
        'content-range': `bytes ${start}-${end}/${st.size}`,
        'content-length': end - start + 1,
      });
      return fs.createReadStream(filePath, { start, end }).pipe(res);
    }
  }
  res.writeHead(200, { ...baseHeaders, 'content-length': st.size });
  fs.createReadStream(filePath).pipe(res);
}

function esc(s) {
  return String(s).replace(/[&<>"']/g, (c) => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

function renderIndex(res, base) {
  const clips = listClips();
  const rows = clips.map((c) => {
    const clipUrl = `${base}/clips/${encodeURIComponent(c.name)}`;
    const kb = Math.max(1, Math.round(c.size / 1024));
    return `<figure>
      <video controls preload="metadata" poster="${base}/thumb/${encodeURIComponent(c.name)}.png" src="${clipUrl}"></video>
      <figcaption><a href="${clipUrl}">${esc(c.name)}</a> · ${kb} KB</figcaption>
    </figure>`;
  }).join('\n');
  const body = clips.length
    ? rows
    : '<p class="empty">No recording has finalized yet. A clip appears here once the browser context closes (browser is closed or the session ends).</p>';
  const html = `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>Poseidon browser verification</title>
<style>
  :root { color-scheme: light dark; }
  body { font: 15px/1.5 system-ui, sans-serif; max-width: 900px; margin: 2rem auto; padding: 0 1rem; }
  h1 { font-size: 1.3rem; }
  .sub { opacity: .7; margin-top: -.5rem; }
  figure { margin: 1.5rem 0; }
  video { width: 100%; border-radius: 8px; background: #000; }
  figcaption { font-size: .85rem; opacity: .8; margin-top: .35rem; }
  .empty { opacity: .7; }
</style></head>
<body>
  <h1>🎥 Browser verification recording</h1>
  <p class="sub">Headless-browser session recorded by the Poseidon build vessel while verifying its change.</p>
  ${body}
</body></html>`;
  res.writeHead(200, { 'content-type': 'text/html; charset=utf-8', 'cache-control': 'no-cache' });
  res.end(html);
}

const server = http.createServer(async (req, res) => {
  let pathname;
  try {
    pathname = decodeURIComponent(new URL(req.url, 'http://localhost').pathname);
  } catch {
    return notFound(res);
  }

  // Tokenless liveness probe (reveals only that a server runs) for the
  // expose-dev-stack `curl .../healthz` verify pattern.
  if (pathname === '/healthz') {
    res.writeHead(200, { 'content-type': 'text/plain' });
    return res.end('ok');
  }

  const parts = pathname.split('/').filter(Boolean);
  if (parts.length === 0 || !tokenMatches(parts[0])) return notFound(res);

  const base = `/${parts[0]}`;
  const rest = parts.slice(1);

  if (rest.length === 0) return renderIndex(res, base);

  if (rest[0] === 'clips' && rest.length === 2) {
    const fp = safeClipPath(rest[1]);
    if (!fp) return notFound(res);
    return serveFile(req, res, fp, 'video/webm');
  }

  if (rest[0] === 'thumb' && rest.length === 2 && rest[1].endsWith('.png')) {
    const clip = rest[1].slice(0, -'.png'.length);
    if (!safeClipPath(clip)) return notFound(res);
    const thumb = await thumbnailFor(clip);
    if (!thumb) return notFound(res);
    return serveFile(req, res, thumb, 'image/png');
  }

  // Stable aliases for the newest clip, handy for a PR embed that shouldn't
  // hard-code a hashed filename.
  if (rest.length === 1 && (rest[0] === 'latest.webm' || rest[0] === 'latest.png')) {
    const clips = listClips();
    if (clips.length === 0) return notFound(res);
    const newest = clips[0].name;
    if (rest[0] === 'latest.webm') return serveFile(req, res, path.join(CLIP_DIR, newest), 'video/webm');
    const thumb = await thumbnailFor(newest);
    if (!thumb) return notFound(res);
    return serveFile(req, res, thumb, 'image/png');
  }

  return notFound(res);
});

deleteExpiredClips();
setInterval(deleteExpiredClips, SWEEP_EVERY_MS).unref();

server.listen(PORT, '0.0.0.0', () => {
  console.log(`recording-server: listening on :${PORT}, serving ${CLIP_DIR}`);
});
