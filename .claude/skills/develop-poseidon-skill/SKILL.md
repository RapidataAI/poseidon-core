---
name: develop-poseidon-skill
description: Write, change or review a Poseidon pack skill or rule against the authoring standard, and iterate it on a running agent. Use when someone wants a new skill, says "let's iterate on [some agent behavior]", or a skill or rule under `packs/` misleads agents. NOT for publishing a pack (manage-packs).
---

# Develop a Poseidon skill

Every session pays for the rules and skill descriptions it loads, so each line has to stop a real failure.

## Where it goes

| Pack | Put it here when |
|---|---|
| `packs/platform/` | it is about a core gateway feature |
| `packs/modules/<id>/` | it is about one core module's `/agent/*` routes; it loads only where the module is on |
| `org/<org>` (pack store) | it holds one organization's conventions, infrastructure or data |
| `user/<user id>` (pack store) | it is one person's own workflow |

Org and user packs are never in git (CI refuses them). Read and publish them through
`packs/platform/skills/manage-packs/SKILL.md`. An out-of-tree module ships its skills in its vessel image's `packs/`.

## The standard

1. **Keep a line only if the agent would get it wrong without it** and would not go and look. Drop architecture tours,
   history, generic advice, and what an error message or a lint already says.
2. **Put what prevents mistakes in the first screen**: when it applies, the forbidden moves, and the traps that give
   a wrong result without an error. Agents often read no further. Move catalogs and long recipes to files beside `SKILL.md`.
3. **Remember that the reader of a shipped skill cannot see Poseidon's source.** Give it the endpoint, the field names and one
   working example, using `poseidon-api` for every `/agent/*` call.
4. **Give a fact one owner** and point to it from elsewhere. Fix a contradiction between two loaded rules in the text.
5. **Write a fact that changes as the command that finds it**: no counts, versions, ports or pins.
6. **Turn a rule without exceptions into a lint, a hook or a gateway check**, then delete its prose. An ignored rule gets
   shorter or enforced, never bold or in capitals.
7. **Write plain full sentences and give the reason in one clause.**
8. **Stay neutral**: no organization's names in a platform or module pack, and nothing only one harness understands.
9. **Name the failure in the PR** (an issue, a correction, an eval case) and show that case before and after.

A harness built-in that publishes outside the deployment or duplicates a Poseidon feature is switched off in that
harness module's settings (Claude Code: `gateway/modules/claude/settings/settings.go`), not argued against in a skill.

## Frontmatter

```yaml
---
name: <the directory's name>
description: "<What it does>. Use for \"<words people type>\"."
---
```

- The description only decides whether the agent opens the file, so keep it to about two sentences on one line. Mechanism and
  caveats go in the body. Quote it when it holds `: ` or ` #`, which YAML would otherwise cut or refuse.
- `listed: false` keeps a skill out of the list every session loads. Use it only when a prompt, an always-loaded rule or a
  listed skill names its path, because nothing else leads an agent there.
- `requires: exposures` installs a platform skill only where the deployment has that feature. A file in
  `packs/modules/<id>/` needs no `requires:`.
- `paths:` on a rule loads it only for matching files. A rule without it is always loaded and counts against a cap.
- `replaces: <rule name>` on an org or user rule swaps out a less specific one.

`go test ./pkg/packs -v` lints the packs in git and logs warnings that do not fail the run; fix those in files you touched.

## Iterate on the real agent

Do not iterate in your head: run the agent on a real prompt and read its tool calls, not only its answer.

1. **Write down** the phrase that should trigger the skill and a checkable property of a right answer. Fewer tool calls is
   not success.
2. **Start the local vessel.** Fill in `vessel/.env` from `vessel/.env.example` first; it holds the credentials.
   ```bash
   docker buildx bake core-composite --load
   docker tag poseidon-core-composite:ci poseidon-vessel-composite:ci
   docker compose up vessel      # web terminal on http://localhost:3010
   ```
   `packs/` is mounted read-only. An edited skill body is live at once. A new skill or an edited rule needs a container
   restart, and a changed description needs a fresh session. To load an org pack, copy it to `packs/orgs/<org>/` and do not commit it.
3. **Run a baseline** without the skill (`listed: false`). If it fails, first rule out missing credentials: the local
   vessel has no production data.
4. **Change one thing per round** and rerun in a fresh session. A wrong constant needs a line in the skill; a wrong first source
   needs the steps reordered. If three rounds do not settle it, question the goal.
5. **Try a second prompt** of the same kind with different names, so the skill does not only fit the first.

A change to a platform or module pack ships by PR and reaches sessions once a deployment runs the new platform image.
An org or user pack change reaches the next session after it is published.
