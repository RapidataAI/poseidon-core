# A module owns its skills and rules

A module's skills and rules used to sit in `packs/platform/`, hidden with a `requires: <id>` tag that nothing
checked against a real module id, so the id was written twice and drifted.

## Decision

A module's skills and rules live in `packs/modules/<id>/{skills,rules}/`, under the module's CODEOWNERS line.
The directory is the only place the id is written.

- `LoadAll` folds every module pack into the platform pack and tags each file with its module. `Prune` treats
  the tag as `requires: <id>`, so a disabled module's files are never installed, listed or served.
- Platform stays one pack, so shadowing, profiles, lint and Settings treat module skills as platform skills.
  Skill and rule names are unique across platform and every module pack.
- A module pack holds only `skills/` and `rules/`; lint fails anything else. Hooks, MCP servers and binaries
  ship in the module's vessel image instead (docs/adr/0005).
- A platform skill may not call a route a module owns (`gateway/modules/modules_test.go`).
- `requires:` remains only for org and user packs, which live outside any module directory.

## Considered options

- **Keep `requires:` tags:** the id is written twice and drifts.
- **One pack per module:** every consumer keyed on the platform pack (shadowing, profiles, lint, Settings
  layers) would learn a new kind of pack, for no gain over a tag set at load.
- **Serve module packs from the gateway:** a rolling deploy would serve two trees under one snapshot hash;
  baking them into the image keeps a vessel's skills pinned with its image.

## Consequences

- A change to a module and its skill stays inside one CODEOWNERS area.
- A deployment with a module off carries the module's pack files in its images but never loads them.
