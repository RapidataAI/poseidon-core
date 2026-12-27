---
name: propose-account-change
description: Propose a write to a teammate's connected account for them to approve. Use for "send it from Jordan's calendar". Call the tool directly for your owner's own account.
listed: false
---

# Propose a change to someone else's account

Your tools act as your owner. To act as a teammate, propose the exact call. It waits in their Inbox and runs on
their account only once they approve it.

**On a 403 "has not let you propose", stop** and say in one line that the teammate can add your owner in
Settings → MCP servers → Proposals from teammates. Never fall back to your owner's own account: they would become
the organizer or sender.

```bash
jq -n --arg t "jordan@example.com" --argjson a '{"summary":"Acme x Taylor","startTime":"2026-12-07T13:00:00",
  "endTime":"2026-12-07T13:30:00","timeZone":"Australia/Sydney","attendees":[{"email":"taylor@example.com"}]}' \
  '{target:$t, server:"gcalendar", tool:"create_event", arguments:$a}' \
  | poseidon-api /agent/mcp/changes/propose -X POST -H "Content-Type: application/json" --data-binary @-
```

- `server` and `tool` come from the tool name `mcp__<server>__<tool>`. `arguments` is what you would pass that tool
  yourself, so read its schema from your own connection.
- A proposal can only write. To find a free slot, use your owner's own view of the teammate's calendar.
- Make every proposal the task needs, post the summary as the reply shows, then end your turn. You are woken with
  the outcome but never with the calls' results, which are the teammate's data.
