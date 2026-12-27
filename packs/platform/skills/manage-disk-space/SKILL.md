---
name: manage-disk-space
description: Check and grow the session's disk. Use when you hit "No space left on device", or before a clone, install or build that won't fit.
---

# Manage your session disk space

Only `/data` persists, and `/home/agent/workspace` is a link onto it. It starts at 4Gi by default and grows online to
at most 50Gi. `/tmp` and the docker sidecar's images live outside it and are wiped on restart.

- **Resize once, early, to what the whole task needs** (clone, dependencies, build and a few Gi spare). Don't nibble
  and don't ask for 50Gi by reflex. A resize can take 5–10 minutes, and some storage classes allow only two per
  4 hours.
- **A watcher also grows the disk by itself** once `/data` is about 75% full, to 20Gi and then to 50Gi. It reacts too
  late for a large build and spends the same budget, so check the state before you POST.
- **Don't POST again to hurry a resize.** The second one counts against the budget as well.
- **`size_gi` is the new total**, not the amount to add. A disk cannot shrink.

```bash
df -h /data
du -sh /data/* /data/.[!.]* 2>/dev/null | sort -h | tail
poseidon-api /agent/resize                     # state of the current resize
poseidon-api /agent/resize -X POST -H "Content-Type: application/json" -d '{"size_gi": 20}'
```

`/data/recordings/clips` holds browser recordings; older clips are safe to delete.

The POST only records the request. Follow it with the GET, which returns `requested_gi`, `capacity_gi`, `state` and
`detail`:

| `state` | What to do |
|---|---|
| `pending`, `resizing` | wait a few seconds |
| `retrying`, `detail` says "ongoing mutation" | normal for 5–10 minutes; past about 12, treat it as stuck |
| `retrying`, `detail` says "rate limited" | wait up to 4 hours; build in `/tmp` and tell the user |
| `retrying` with another `detail` | stuck, and you can't fix it; quote `detail` to the user |
| `done` | `df` shows the new size |

**Meanwhile, build in `/tmp`** through the build tool's output-directory option. Treat that build as compile-only:
tests that find the repo root by walking up from the binary fail there.
