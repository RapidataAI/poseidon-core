---
name: customize-sidebar
description: Change the person's own sidebar rules. Use for "customize my sidebar", "put Working on top", "hide Done" or "merged chats should count as done".
---

# Customize the sidebar

The sidebar is built from layered rule files: Poseidon's, the org's, then the person's own. You edit only the
person's own layer, the same text as in Settings › Sidebar.

**A PUT replaces their whole layer**, so read it first and keep what is there.

```bash
# src is their layer; platform holds the syntax by example and the default sections.
poseidon-api /agent/sidebar/rules > /tmp/sidebar.json
jq -r '.src, "--- platform", .platform, "--- org", .org' /tmp/sidebar.json; jq '{warnings, stack}' /tmp/sidebar.json

# Preview: nothing is saved.
jq -n --rawfile src rules.txt '{src:$src}' |
  poseidon-api '/agent/sidebar/rules?dry=1' -X PUT -H 'Content-Type: application/json' --data-binary @- |
  jq '{warnings, sections: [.preview.sections[] | {id, title, total}]}'

# Save: the same call without ?dry=1.
```

1. Write the change:
   - `section <id> "<title>"` with indented `when <condition>`, `place first|last|before <id>|after <id>`, `fold`,
     `page <n>`, `hide` or `show`.
   - Conditions join facts with `and`, `or`, `not`: `state = "waiting"`, `title contains "x"`, `"owner/repo" in pr.repo`,
     `touched within 7d`, `touched older than 2w`, `children > 0`. Text values need quotes.
   - Top-level `drop <id>` and `move <id> first|last|before <id>|after <id>`.
   - `let needs_you = needs_you or <condition>` adds a trigger to Needs you, which always stays on top.
   - The facts are `state`, `done`, `touched`, `title`, `source`, `shared`, `children`, `taint`, `pr.open`,
     `pr.merged` and `pr.repo`. Modules can add more; the conditions in `stack` show the ones in use.
2. Preview until `warnings` is empty. Rules with warnings still save, but the bad line does not apply, and
   one bad clause skips its whole section.
3. Save, and tell the person what moved.

A `403` means that the vessel is shared or someone else opened this chat. The person then saves it in Settings › Sidebar.
