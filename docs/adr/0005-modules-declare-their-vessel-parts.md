# Modules declare their vessel parts

ADR 0002 gave a module its skills and rules (`packs/modules/<id>/`) and kept everything else a vessel runs in
core: a module pack holding `settings.json`, `mcp/` or anything but `skills/` and `rules/` fails lint, because at
platform scope it would grant hooks, permissions and unshadowable MCP servers past the module owner's review.
That kept browser automation in core (`playwright-mcp`, Chromium, the recording hook, the PR body's recording
link) and every harness's CLI in the one platform image every deployment mounts. A module ships its own
vessel image, and an image with no hooks or MCP servers could
carry only binaries and skills: browser automation still could not leave core.

## Decision

A module's vessel image declares everything it adds to a session in its `module.json`, and a module's
release CI lints the image against that declaration. The ban becomes declare-and-lint for module images;
`packs/modules/<id>/` keeps ADR 0002's rule (skills and rules only).

- **One file says what runs.** `module.json` (apiVersion 2) names the directories put on `PATH` (`path`), the
  variables set in every shell (`env`), the MCP servers (`mcp`, files in the packs' `mcp/<id>.yaml` format), the
  hooks file (`hooks`, `{"hooks": {<canonical event>: [groups]}}`, `command` hooks only, run by `poseidon-event`
  for every harness: docs/design/harness-contract.md#module-hooks), the skills and rules (`packs`) and any
  harness directories (`harnesses`, docs/design/harness-contract.md).
  `${MODULE}` is the module's root. `poseidon-init doctor` refuses an unknown apiVersion or field, a path out of the
  module, a variable that changes how every process loads or that the platform owns (`PATH`, `LD_*`, `BASH_ENV`,
  `POSEIDON_*`, …) and any bin, variable or MCP id that two modules, or a module and the platform,
  claim; the agent then does not start.
- **Lint at release.** `poseidon-init lint-module <image root>` fails an MCP or hooks file the image ships
  without `module.json` naming it, a hook whose command is anything but `${MODULE}/<an executable the module
  ships>`, hooks under an apiVersion below 2 or on a key that is no canonical event, a harness directory
  `harness.LintDir` refuses, a non-executable in an extension directory, and a `packs/` holding more than
  `skills/` and `rules/`.
  Core's tests lint every `gateway/modules/*/image` and `hack/module-fixture`; core's images job lints each built
  module image; an out-of-tree module's release runs the same command on its image.
- **Scope.** A module's MCP servers and hooks run in every unprofiled session of a deployment that enables it,
  with the agent's credentials: the same trust as core's own, granted by the person who switched the module on.
  A pack's MCP server of the same id replaces the module's, so an org pack can still override one by proposal.
  A profiled vessel runs a module's MCP server only when its profile's `mcp` names it, and no module's hooks;
  its `PATH`, variables and skills come along, and the profile's own narrowing cuts the skills.
- **Modules reach each other through extension directories, never through each other's files.** A directory
  core's code runs from every mounted module (`/opt/poseidon-modules/*/pr-body.d/*`, the PR hook appending each
  executable's stdout to a PR it saw opened; `prepare-commit-msg.d/*`, git's hook of that name running each with
  its arguments and the vessel's env, `POSEIDON_VESSEL_NAME` and `POSEIDON_SESSION_URL` included) is the contract; a
  failing script is logged and skipped, and a failed `prepare-commit-msg.d` script's edit is undone. A new
  directory is a core change, listed in `moduleExtensionDirs`.
- **Env order.** Container `ENV`, then `share/platform.env`, then `modules.env`, then the org image's
  `/etc/poseidon/org.env`, which may override any module variable, `PATH` included.

## Considered options

- **Keep the ban, ship hooks and MCP servers from core behind the module's switch (now):** every module's
  payload is in every deployment's platform image, and the platform build has to know the module list.
- **Allow them unlinted:** an image could ship a hook nobody reviewed as such; a declaration costs one line.
- **Settings shows each module's MCP servers and hooks:** wanted for review, but out of scope here; the
  declaration is what a future Settings view reads.

## Consequences

- Browser automation is the `browser` module: Chromium, `playwright-mcp`, the recording server
  and hook, the PR body's recording link and the `browser-automation` skill leave the platform image.
- Harness modules can ship their CLIs, wrappers and hooks as images, and a deployment never rebuilds the
  platform for them.
- A module image is self-contained: image volumes carry no `ENV` and nothing can `apt install` into them, so
  shared libraries ship under the module's `lib/` (glibc and the loader always come from the os image).
