---
name: manage-secrets
description: Save a key or connection string as an env var for you or the org. Use for "here's my API key".
---

# Manage secrets

A secret is an env var on one layer: **user** (only this person's sessions, the default) or **org** (everyone's;
admins only). When both have the name, user wins.

- **Every session on that layer can read the value**, so ask for a key with only the rights the task needs, such as a
  read-only database user.
- **A key that can write belongs to approved write runs only** (`skills/request-write-run/`). The person sets it in
  Settings › What sessions get, under "Write runs get: Their own value"; you cannot set it from a vessel.
- **Pipe the value on stdin**, never as an argument, and never repeat it in chat. Quote the `hint` from the reply.

```bash
printf '%s' 'mongodb://reader:…@host/db' | poseidon-secret set MONGO_URL
printf '%s' "$VALUE" | poseidon-secret set BILLING_API_KEY org
poseidon-secret rm MONGO_URL
poseidon-secret refresh          # re-read the env after a change in Settings
```

With `inEnv: true` in the reply, your next shell command already sees the variable. MCP servers get it after your
turn ends. Tell the person which layer you stored it on.

- `403`: the person is not an org admin, the vessel is shared, or someone else opened this chat. The person saves it
  in Settings instead.
- `409`: infrastructure manages that org name. Set it on `user` to override it.
