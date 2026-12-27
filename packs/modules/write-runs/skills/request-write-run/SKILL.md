---
name: request-write-run
description: Get a one-shot ops script approved and run with write access you lack. Use for a queue replay, re-running failed runs, a data repair or a backfill; not for anything a PR can do.
---

# Request a write run

You write a script, a person reads and approves its exact bytes, and it runs outside your shell with a
write credential you never hold. Use it for one-shot work that cannot be committed: replaying a dead-letter
queue, re-running failed jobs, repairing documents, restarting a stuck deployment, a backfill.

## What you must not do

- **Do not use a run when the change can be a PR.** A config value, a handler guard, a migration or a job
  definition belongs in its repo, where it gets tests, history and a rollback.
- **Do not bundle or repeat a run that moves money** (payment-provider writes, customer funds). Each execution,
  retries included, needs its own fresh one-run proposal that a person approves in the dashboard.
- **Never run destructive DDL:** `DROP`, `TRUNCATE`, `RENAME`, an `ALTER` that rewrites or removes data, index
  changes on existing prod tables, or replacing a live object's definition.
- **Do not work around a missing capability.** If the one you need is absent or not `available`, tell the
  person what is missing and stop.
- **Do not propose before you dry-run.** The gateway accepts a proposal without `dryRunOutput`, but then the
  reviewer has nothing to check.
- **Do not poll for the decision.** End your turn after proposing; the decision wakes you as a new turn.
- **Do not edit the script after approval.** The approval is bound to the script's hash, so any change is a
  new proposal.
- **Do not start a run again just to check it.** Every start executes the script against the real system.

**Ask once.** Every approval interrupts a person, so put all the writes this task needs in one environment
into one script. Keep test and prod in separate runs, so the person sees the test result before approving
prod. Also split where a person must judge the first result before the next step.

## 1. Check what can be granted

```bash
poseidon-api /agent/run/capabilities | jq '.capabilities, .runSecrets'
```

Each entry says what the capability may do (`summary`), what it never does (`neverDoes`), whether it is
`available` (if not, `unavailable` says what is missing), and which `scopes` it allows. One with `scopeNeeded` is written `<name>-><scope>`, for example
`mongo:write->orders` or `gcs:write->my-bucket/some/folder`. Ask for the narrowest set that does the job.
List every call the script makes, reads included, and ask for all their scopes in the first proposal: a
missing one fails the run and costs another approval.

## 2. Write the script and dry-run it

Save it as `/data/workspace/.poseidon/runs/<slug>.sh`. The first line must be `#!/usr/bin/env bash`, with
`set -euo pipefail` near the top. Aim for under 40 lines.

```bash
#!/usr/bin/env bash
set -euo pipefail
BUCKET=example-prod-uploads
mapfile -t OBJECTS <<'NAMES'
0f3c/video.mp4
81aa/video.mp4
NAMES
found=()
for o in "${OBJECTS[@]}"; do
  if gcloud storage objects describe "gs://$BUCKET/$o" >/dev/null 2>&1; then found+=("gs://$BUCKET/$o"); fi
done
echo "${#found[@]} of ${#OBJECTS[@]} objects exist"
[ "${#found[@]}" -gt 0 ] || exit 0
# POSEIDON_RUN_ID is set only in an approved run, so a dry run stops here.
[ -n "${POSEIDON_RUN_ID:-}" ] || { echo "dry run: would delete ${#found[@]} objects"; exit 0; }
printf '%s\n' "${found[@]}" | gcloud storage rm -I
echo "deleted ${#found[@]} objects"
```

- **Name explicit ids, not a broad filter.** `{status: "failed"}` can match other records by the time it runs.
- **Keep everything that decides the effect inside the script.** The approval does not cover a sourced file,
  an `eval`, a `curl … | bash` or a data file under `/data`, all of which can change afterwards. If the script
  must read a data file, check its sha256 first. Literal code in a client's flag, such as `mongosh --eval '…'`,
  is fine.
- **Print counts before and after each change,** make the script safe to run twice, and end with a check of
  the result. The log is the only evidence of what happened.
- **Print progress.** A script that prints nothing for `timeoutSeconds` (default 900, at most 3600) is
  killed; one that keeps printing may run for 8 hours.

**The run's environment differs from your shell:**

- `PATH` holds only system directories, so tools installed under `~/.local` or by mise are missing. Check
  with `PATH=/usr/local/bin:/usr/bin:/bin command -v <tool>`.
- It starts in an empty directory that is also `$HOME` and is deleted at the end. Use absolute paths for
  inputs and outputs, and do not rely on a login or config file under `~`.
- There is no terminal, so nothing can prompt.
- Write credentials arrive under the usual names (`$MONGODB_URI`, `$RABBITMQ_URL`, `$KUBECONFIG`), so the
  script you dry-ran works unchanged. A scoped capability also exports its approved scope, for example
  `$POSEIDON_RUN_SCOPE_MONGO_WRITE`.
- The person's saved secrets (Settings › What sessions get) carry over. Names that could redirect a tool or
  load code are dropped silently: proxy, CA and package-index variables, `KUBECONFIG`,
  `PGHOST`, `PGUSER`, `PGDATABASE`, `GOOGLE_APPLICATION_CREDENTIALS`, `AWS_PROFILE` and similar. Set such a
  value inside the script.
- Secrets listed in `.runSecrets` get a different value in runs, such as a write token where your session has a
  read-only one. If a secret needs a write value and has none, ask the owner to set it there ("Write runs get:
  Their own value"). You cannot set it from a session.
- Variables the deployment sets on your vessel, such as a read-only `MONGODB_URI`, are **unset** in a run
  unless a capability provides them.
- `gcs:write` provides a token for `gcloud storage` and, as `$GCS_ACCESS_TOKEN`, for `curl`; `gsutil` ignores
  it. It lasts one hour and is not refreshed. Deleted objects are gone for good in a bucket without versioning.

Run the script in your session with your read-only credentials, and keep the output for the proposal.

## 3. Propose, then end your turn

Let `jq` build the JSON; escaping a script by hand corrupts it.

```bash
jq -n --rawfile script /data/workspace/.poseidon/runs/replay-dlq.sh \
  --arg session "${POSEIDON_SESSION_KEY:-}" \
  '{slug: "replay-dlq",
    intent: "Replay the order events dead-lettered during the 02:14 outage",
    blastRadius: "republishes <= 812 messages to orders.retry; inserts <= 6 docs into orders.quarantine",
    dryRunOutput: "matched 806 replayable / 6 missing customerId",
    capabilities: ["rabbitmq:write", "mongo:write->orders"],
    script: $script, sessionKey: $session}' \
| poseidon-api /agent/run/propose -X POST -H 'Content-Type: application/json' --data-binary @-
```

- `blastRadius` states numbers and targets, never "cleans up the bad records".
- `capabilities` is `["noop"]` for a run that needs no granted credential.
- `sessionKey` brings the approval card and the result back to this chat.
- `replaces: <runId>` belongs on every corrected proposal, so the reviewer sees only what changed. It works
  once the old run has failed, expired, or been rejected or withdrawn.

If the reply contains `warnings`, the script does something its hash does not cover. Withdraw the run, fix
the script and propose again. Withdrawing also works for any mistake you find before the run starts:

```bash
poseidon-api /agent/run/withdraw -X POST -H 'Content-Type: application/json' \
  -d '{"runId": 41, "reason": "the filter misses the tenant id"}'
```

## 4. After the decision

- **Approved:** the turn says whether the run already started. Only if it says nothing has run yet, start it
  before the window closes (30 minutes and one start by default):

  ```bash
  poseidon-api /agent/run/start -X POST -H 'Content-Type: application/json' -d '{"runId": 41}'
  ```

  For a long run, end your turn; its completion wakes you.
- **Rejected:** address the reason in a new proposal. If the objection is to the approach, ask the person
  instead of guessing another variant.
- **Finished:** read `/data/.poseidon/runs/<runId>/out.log` and report what changed, in the numbers the log
  shows. If the log is missing, read the gateway's copy, which also holds failures from before the script started:
  `poseidon-api "/agent/run/status?runId=41" | jq -r .output`.
- **Failed:** find the cause in the output, and check what was already changed before proposing a fix.

Close by offering the PR that prevents a repeat: "806 republished, 6 quarantined. Want the null-`customerId`
guard as a PR?"
