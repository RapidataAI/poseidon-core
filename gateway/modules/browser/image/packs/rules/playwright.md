**Playwright** browsers live on the PVC (`$PLAYWRIGHT_BROWSERS_PATH`): run `npx playwright install
--only-shell chromium` in the repo for its locked revision. If it hangs extracting, delete the half-extracted
`$PLAYWRIGHT_BROWSERS_PATH/chromium_headless_shell-<rev>` and rerun it under node 22:
`npx -y -p node@22 -- npx playwright install --only-shell chromium`.
Firefox and WebKit (Safari's engine) launch too: `npx playwright install firefox webkit`, about 300 MB each.
Run a repo's Firefox and Safari projects instead of reporting them as untestable here.
