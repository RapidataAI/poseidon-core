---
name: share-files
description: Upload a file and get a URL that outlives this session. Use for a deliverable, a screenshot, "give me a link to it", "host this", or a file an MCP write must fetch.
---

# Share a file on a durable URL

`/data` and this session's exposed URLs die with the vessel. The **file dump** keeps a file under your owner's
prefix, so its link still works after the session is gone. Use it for artifacts, not for source code (that is
a PR). It is the default place for deliverables; publish to an external service only when the user asks.

## Before you upload

- **A document a human reads goes up as `text/html`, never Markdown.** Nothing renders Markdown in front of the
  dump, so a `.md` link shows raw `##` and `|---|`. Don't upload the `.md` draft beside the page either. The
  exceptions are a file that is consumed as Markdown (a `CLAUDE.md`, a skill) and a file the user asked for by
  extension.
- **Give every page its own folder: `path=<topic>/index.html`.** The folder URL then serves it, and only a page in
  a folder can load its own images and scripts. The page needs a real `<title>`, light and dark via
  `prefers-color-scheme`, and a layout that survives a phone.
- **Any signed-in user with the link can read an upload**, although chats are private. Don't treat it as a secret.
- **`public=true` removes the login for that one object.** Use it only when the user explicitly wants that, and
  never for anything derived from customer data. It does not promise internet access either: the dump may sit on
  an internal-only ingress.
- **Uploading the same `path` overwrites it** and resets its public flag. Put a date in the path to keep versions.

## Upload

```bash
poseidon-api "/agent/dump?path=reports/latency/index.html" -X POST \
  -H "Content-Type: text/html" --data-binary @index.html | jq -r .url
```

The reply is `{url, objectPath, public, size, contentType}`. Always hand over the returned `url`, never one you
built from `path`: once a chat is shared with a collaborator, uploads land under `shared/<vessel>/` instead.
Nothing uploaded expires, and one upload is capped at 2 GiB by default.

In the same message, hand it over as:

- **An image:** `![what it shows](url)`, which the chat renders inline. The user never sees a PNG you only `Read`.
- **An interactive page to preview in chat:** the URL with its explicit `.html` file name and this exact title:
  `[Checkout funnel](https://poseidon.example/dump/ada/funnel/index.html "Poseidon visualization")`.
- **A file to save** (archive, video, big export): link `url?download=1`, which downloads it under its own name. The
  plain `url` plays a video inline. Never wrap a file in an HTML page to get a download link.
- **Anything else:** `[report](url)`.

## What a page can load

Pages run in a sandbox without the viewer's login. When a signed-in viewer opens a private page, the dump
redirects to a `/dump/_grant/<token>/…` URL that can read the page's folder and everything below it for 2 hours.

- **Use relative paths at or below the page's folder.** `../shared/logo.png` and root-absolute `/assets/x.js` bounce
  to login. For a built app, set a relative base (Vite `base: './'`) and upload every file into one folder.
- **`localStorage`, `sessionStorage` and `document.cookie` throw `SecurityError`**, and calls to Poseidon's API fail.
  Shim storage in the page head if the app needs it.
- **A public page gets no grant.** Inline its files as `data:` URIs, or make each one `public=true` too, with the
  user's explicit OK.
- **Hand over the plain link**, not the `_grant` URL from the address bar, which expires.
- Compress images: 1600 px WebP at quality 72 is about 70 KB.

**Verify a page with its own files as a browser would.** Your bearer authenticates every request, so `curl`, or a
Playwright context with `extraHTTPHeaders`, shows a page that is broken for humans as fine. This script sends the
bearer on the main navigation only. Run it with `node`, not through the Playwright MCP, whose sandbox has no
`process`:

```bash
cat > /tmp/verify-dump.cjs <<'EOS'
const { chromium } = require('playwright-core');
(async () => {
  const browser = await chromium.launch({ executablePath: process.env.CHROME });
  const page = await browser.newPage({ ignoreHTTPSErrors: true });
  const bounced = [];
  page.on('response', (r) => { const q = r.request();
    if (!q.isNavigationRequest() && r.status() >= 300 && r.status() < 400) bounced.push(r.url()); });
  await page.route('**/*', (route, req) => {
    const h = req.headers();
    if (req.isNavigationRequest() && req.frame() === page.mainFrame()) {
      h.authorization = `Bearer ${process.env.POSEIDON_AUTH_TOKEN}`;
      h['x-poseidon-vessel'] = process.env.POSEIDON_VESSEL_NAME;
    }
    route.continue({ headers: h });
  });
  await page.goto(process.argv[2], { waitUntil: 'load' });
  const broken = await page.$$eval('img', (a) => a.filter((i) => !i.naturalWidth).map((i) => i.src));
  console.log(JSON.stringify({ final: page.url(), broken, bounced }));
  await browser.close();
  process.exit(broken.length || bounced.length ? 1 : 0);
})();
EOS
B=/opt/poseidon-modules/browser   # the browser module's Chromium; without the module, skip this check
NODE_PATH=$B/playwright/lib/node_modules/@playwright/mcp/node_modules CHROME=$B/chromium LD_LIBRARY_PATH=$B/lib \
  node /tmp/verify-dump.cjs "<url from the upload>"
```

Exit 0 means every image loaded. Exit 1 lists the broken images and the files that bounced to login.

## A file an MCP write must fetch or carry: `publish=true`

An `/agent/mcp/*` request is capped at 1 MiB, and some servers fetch files themselves. For those, stage the file
and paste the returned `publishRef` verbatim into the write:

```bash
poseidon-api "/agent/dump?path=slides/q3/pnl.png&publish=true" -X POST \
  -H "Content-Type: image/png" --data-binary @pnl.png | jq -r .publishRef
```

- In a write it works in three places: the image URL of a Slides or Docs request, `base64Content` of Drive's
  `create_file`, and `attachments[].content` of Gmail's `create_draft`. Anywhere else the write is still held, but the
  whole change set fails once the owner approves it.
- In a reply that posts to Google Chat, an image shows only as `![what it shows](publishRef)`.
- Only your owner can open a staged file. Once the write is approved and sent, the staged copy is deleted, so stage
  the file again for the next write.
- **Never use a `public=true` object, your product's media storage or a third-party host instead.** Those stay public
  long after the document has copied the file.

## Read, list, delete

```bash
poseidon-api "/dump/<objectPath>"                                     # read any owner's file, as your owner could
poseidon-api "/agent/dump?prefix=reports/" | jq '.items[] | {path, url, size, public}'
poseidon-api "/agent/dump?path=reports/latency.csv" -X DELETE         # one object, irreversible
```

- The list is a plain string-prefix match over your owner's files: `limit=` defaults to 200 (at most 1000), and
  `truncated: true` means you did not see everything.
- If something should not have been uploaded, delete it. Overwriting leaves the link live.
