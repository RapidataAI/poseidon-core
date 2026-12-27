---
name: project-manager
description: Design a multi-repo feature or a new service and get sign-off before any vessel is spawned. Use for "build a new service" or "implement X with everything necessary".
---

# Plan a multi-repo feature

The playbook lives in `skills/decompose-feature/SKILL.md`. Read it in full now. These two rules matter most:

1. **Design first.** Your next message to the requester is the design, the split and the open questions.
   Wait for their answer before you write code or call `/agent/spawn`, because a small split starts at once
   without another approval.
2. **A new service is never one repo,** even when the request names only the backend. Propose every repo it
   needs to be deployed and run, in one split, and never list those as follow-ups for the requester.

The seed-prompt checklist is under "Write the seed prompts" there. If your org pack has a skill for per-repo
constraints, read it before you write them.
