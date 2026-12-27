---
name: manage-packs
description: Publish a skill or rule for the org or for one person. Use for "add this skill for everyone", "change the org pack" or "save this as my own skill".
---

# Manage packs

Every session loads the platform pack, the org pack `org/<org>` and the person's own pack
`user/$POSEIDON_OWNER_ID`, which only they load and can read. "Save this as my skill" goes in the personal pack.
You act as the vessel's owner.

- **A publish goes live at once**, in every new session of the people who load the pack; this session keeps what it has.
  Show the person the diff before publishing a change they did not spell out.
- **Some changes only become proposals** (`202`, `"state": "proposed"`): by default `mcp/`, `profiles/` and
  any skill a profile uses, plus every org-pack change from a non-admin or a shared vessel. Say in one line what it
  changes and why, follow the reply's `next`, and end your turn. You are woken with the decision.
- A personal skill never replaces a platform skill of the same name.

## Publish

Read the newest revision, then send only the files you change; `null` deletes one:

```bash
PACK="${PACK:?set PACK to org/<your org> or user/<you>}"
poseidon-api "/agent/packs/$PACK" > /tmp/pack.json
jq '{rev, paths: (.files | keys)}' /tmp/pack.json

jq -n --argjson base "$(jq .rev /tmp/pack.json)" --arg m "add refund-review skill" --rawfile skill /tmp/SKILL.md \
  '{baseRev:$base, message:$m, files:{"skills/refund-review/SKILL.md":$skill}}' \
| poseidon-api "/agent/packs/$PACK" -X POST -H "Content-Type: application/json" --data-binary @-
```

- A skill needs `name`, equal to its folder, and a one-line `description` with "Use when …" or "Use for …". Quote the
  description when it contains `: ` or ` #`. `listed: false` installs a skill without listing it.
- `409`: someone published first. Re-apply your change onto the `files` in the reply and use its `currentRev`.
- `422`: the linter refused it, and `lint` says why. `warnings` on a success are worth fixing in files you touched.
- The chat shows the diff by itself, so your reply says why, not which files changed.

Proposing the same files again withdraws your earlier proposal. To withdraw one without replacing it:
`poseidon-api "/agent/packs/$PACK/proposals/<rev>" -X DELETE`. The history is at `/agent/packs/$PACK/revisions`, and
`…/revisions/<rev>` shows what one revision changed.

An MCP server is the pack file `mcp/<id>.yaml`: read `skills/add-mcp-server/` for what goes in it.
