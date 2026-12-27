---
name: browser-automation
description: Drive a real headless browser with the `browser_*` tools. Use when you must click, fill a form, or read a page where `curl` returns an empty shell.
---

# Browser automation

The `browser_*` tools drive one headless Chromium through the Playwright MCP server. Use them for pages that need
JavaScript, clicks or a visual check; use `curl` for static pages and APIs.

## Logins and secrets

- **Never type, ask for or store a password, and never use a session cookie**, not even one the owner pastes into
  chat. The transcript keeps it, so tell them to sign out of that site everywhere, which revokes the session.
- **Never lift a token out of the browser** for `curl` or an SDK. API calls use their own credentials.
- **Every session starts with an empty profile.** For a page behind a login, use the org pack's login skill or a URL it
  names for agents. If there is none, stop and ask the owner. Stop at 2FA and captchas too.
- **A site that signs in through the org's Google Workspace cannot be reached**, because its 2-Step Verification
  refuses the pod's browser. Don't build a relay. What works instead:
  - a login the site offers without Workspace, such as a QR code: send the owner a screenshot
    (`skills/share-files/`) to scan with their phone;
  - the site's API, with a key the owner saves (`skills/manage-secrets/`);
  - running the automation on the owner's own machine.

## Every session is recorded, and the recording has no login

Anyone with the link can watch the clip, and opening a PR appends the link to the PR body.

- Don't open a page showing secrets or private data that you would not post publicly.
- On a PR in a **public repository**, delete the recording section from the body (`gh pr edit --body …`) unless the
  clip shows nothing private.
- Call `browser_close` before you open the PR, so that the clip is finished and its thumbnail shows.
- The link only works while this vessel is awake, so don't promise that it lasts.

## Working with it

- Prefer `browser_snapshot` to screenshots: it is cheaper and gives you the element refs to click. Refs belong to one
  snapshot, so take a new one after each interaction.
- Take a screenshot only when the look is the question. To show it to the user, upload it (`skills/share-files/`) and
  embed it as `![alt](url)`.
- **Sub-agents share this one browser.** Parallel ones should launch their own headless Chromium, and check the page
  URL that each call returns.
