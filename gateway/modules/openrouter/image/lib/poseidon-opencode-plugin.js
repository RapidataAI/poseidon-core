// Poseidon OpenCode plugin — the Observe bridge for harness: opencode.
//
// OpenCode has no Claude-compatible hook bus, so this plugin (loaded by the
// shared serve daemon from the config dir the entrypoint seeds) maps its hooks
// and event stream onto Poseidon's canonical events, each handed to
// poseidon-event (docs/design/harness-contract.md), which runs the pod's
// reactions and reports to the gateway:
//
//   session.inbox.enqueued (user)  -> turn.started; the prompt only for a turn
//                                     typed into the TUI (Poseidon's own carry
//                                     msg_poseidon* ids)
//   tool execute.before            -> tool.started
//   tool execute.after             -> tool.finished
//   permission.asked               -> turn.waiting (question)
//   permission.replied/.rejected   -> turn.resumed
//   form.created (question)        -> tool.started as AskUserQuestion, whose
//                                     decision posts it to the dashboard; when it
//                                     declines, turn.waiting (question)
//   form.replied/.cancelled        -> turn.resumed
//   session.execution.succeeded/   -> turn.ended, its text read back from the
//     .interrupted                    daemon (poseidon-opencode-turn-end.sh)
//   session.execution.failed       -> turn.failed, from the same helper
//
// The daemon loads one instance of this plugin per location (workdir), and the
// event stream is server-wide: every instance sees every session's events. So
// each instance acts only on sessions in its own directory, or one turn would
// fire once per open chat. Child (subagent) sessions are skipped for the turn
// lifecycle: their turn end is not the agent's.
//
// Everything is best-effort and detached — except the dashboard-questions
// decision, which this file has to read before it can answer a blocking ask,
// and what a tool's result carries for the model (see runCapture) — and any
// failure here must never break a turn.
import { spawn } from "node:child_process"

export default {
  id: "poseidon",
  async setup(ctx) {
    const here = ctx.location.directory
    const srv = `http://127.0.0.1:${process.env.POSEIDON_OPENCODE_PORT || "18790"}`
    const auth = "Basic " + Buffer.from(`opencode:${process.env.OPENCODE_PASSWORD || ""}`).toString("base64")
    const sessionsDir = `${process.env.DATA_DIR || "/data"}/sessions`
    const dashboardQuestions = process.env.POSEIDON_DASHBOARD_QUESTIONS === "1"
    const sessionKey = here.startsWith(sessionsDir + "/") ? here.slice(sessionsDir.length + 1).split("/")[0] : ""

    // What the model reads back as the "answer" once the question is safely on
    // the dashboard — the wording the Claude hook feeds its deny decision, for
    // the same reason: the turn must end here, not spin asking again.
    const POSTED_TO_DASHBOARD =
      "Your question has been posted to the user's dashboard, where they will answer it with buttons. " +
      "Do NOT ask again — end your turn now. You will be resumed with the user's answer as a new message when they respond."

    // sessionID -> {dir, child}, filled lazily from the daemon.
    const sessions = new Map()
    // form ids already intercepted, and the subset this file answered itself:
    // posting a second dashboard card (or a second answer) for one ask is not idempotent.
    const askedSeen = new Set()
    const answeredByUs = new Set()
    const startedAt = new Map()

    const sessionOf = async (id) => {
      if (!id) return undefined
      if (sessions.has(id)) return sessions.get(id)
      try {
        // Events are handled one at a time, so a hung lookup must not hold up the rest.
        const info = await Promise.race([
          ctx.session.get({ sessionID: id }),
          new Promise((_, reject) => setTimeout(() => reject(new Error("timeout")), 10000).unref?.()),
        ])
        const s = { dir: info?.location?.directory, child: Boolean(info?.parentID) }
        sessions.set(id, s)
        return s
      } catch {}
      return undefined
    }

    // run hands one canonical event to poseidon-event (or a script to the module's own helper), detached
    // so it never sits on the daemon's event loop or a turn boundary.
    const run = (bin, args, payload, { fromPath = false } = {}) => {
      try {
        const cmd = fromPath ? bin : `${process.env.POSEIDON_BIN || "/opt/poseidon/bin"}/${bin}`
        const child = spawn(cmd, args, {
          cwd: here,
          env: { ...process.env, POSEIDON_SESSION_KEY: sessionKey, POSEIDON_WORKDIR: here },
          stdio: ["pipe", "ignore", "ignore"],
          detached: true,
        })
        child.on("error", () => {})
        child.stdin.on("error", () => {})
        child.stdin.end(JSON.stringify(payload ?? {}))
        child.unref()
      } catch {}
    }
    const emit = (event, data) => run("poseidon-event", [event], { cwd: here, ...data })
    // A turn's boundaries reach the gateway in the order they happened: each waits for the one before it.
    let boundaries = Promise.resolve()
    const ordered = (bin, args, payload, opts) => {
      boundaries = boundaries.then(() => runCapture(bin, args, payload, { timeoutMs: 30000, ...opts }))
    }
    const emitBoundary = (event, data) => ordered("poseidon-event", [event], { cwd: here, ...data })

    const emitOtel = (ev) => {
      if (!process.env.POSEIDON_AGENT_OTLP_ENDPOINT || !ev) return
      run("poseidon-init", ["emit-otel", "--service", "opencode"], ev)
    }

    // runCapture is run's exception: poseidon-event prints a tool.started's decision and a
    // tool.finished's context on stdout, which the question arm and the tool's result wait for.
    // Bounded and non-throwing — a wedged hook resolves empty, which reads as
    // "declined" and leaves the question in the pane for a human.
    const runCapture = (bin, args, payload, { fromPath = false, timeoutMs = 10000 } = {}) =>
      new Promise((resolve) => {
        let out = ""
        let settled = false
        const finish = (v) => {
          if (settled) return
          settled = true
          resolve(v)
        }
        try {
          const cmd = fromPath ? bin : `${process.env.POSEIDON_BIN || "/opt/poseidon/bin"}/${bin}`
          const child = spawn(cmd, args, {
            cwd: here,
            env: { ...process.env, POSEIDON_SESSION_KEY: sessionKey, POSEIDON_WORKDIR: here },
            stdio: ["pipe", "pipe", "inherit"],
            // Its own process group, so a timeout kills the poseidon-event a helper started too.
            detached: true,
          })
          const timer = setTimeout(() => {
            try {
              process.kill(-child.pid, "SIGKILL")
            } catch {}
            finish("")
          }, timeoutMs)
          timer.unref?.()
          child.on("error", () => {
            clearTimeout(timer)
            finish("")
          })
          child.on("close", () => {
            clearTimeout(timer)
            finish(out)
          })
          child.stdout.on("data", (chunk) => {
            out += chunk
          })
          child.stdin.on("error", () => {})
          child.stdin.end(JSON.stringify(payload ?? {}))
        } catch {
          finish("")
        }
      })

    // answerAsked fills every field of a pending question form with the
    // dashboard notice; a multiselect field takes its answer as a list.
    const answerAsked = async (form) => {
      const answer = {}
      for (const f of form.fields || []) answer[f.key] = f.type === "multiselect" ? [POSTED_TO_DASHBOARD] : POSTED_TO_DASHBOARD
      try {
        const res = await fetch(
          `${srv}/api/session/${encodeURIComponent(form.sessionID)}/form/${encodeURIComponent(form.id)}/reply`,
          {
            method: "POST",
            signal: AbortSignal.timeout(10000),
            headers: { "content-type": "application/json", authorization: auth },
            body: JSON.stringify({ answer }),
          },
        )
        return res.ok
      } catch {}
      return false
    }

    const textOf = (result) =>
      (result?.content || [])
        .filter((c) => c?.type === "text" && c.text)
        .map((c) => c.text)
        .join("\n")

    const contextOf = (said) => {
      try {
        return JSON.parse(said).context || ""
      } catch {
        return ""
      }
    }

    await ctx.tool.hook("execute.before", (event) => {
      emit("tool.started", { name: event.tool || "", input: event.input || {} })
      if (event.id) startedAt.set(event.id, Date.now())
    })

    await ctx.tool.hook("execute.after", async (event) => {
      const started = startedAt.get(event.id)
      startedAt.delete(event.id)
      const durationMs = started === undefined ? undefined : Date.now() - started
      const failed = event.status !== "completed"
      const output = failed ? "" : textOf(event.result)
      const said = await runCapture(
        "poseidon-event",
        ["tool.finished"],
        {
          cwd: here,
          session_id: event.sessionID || "",
          name: event.tool || "",
          input: event.input || {},
          output,
          ...(failed ? { error: event.error?.message || "failed" } : {}),
          ...(durationMs === undefined ? {} : { durationMs }),
        },
        { timeoutMs: 5000 },
      )
      // What Poseidon has to say about the command reaches the model as the end of its result.
      const note = contextOf(said)
      if (note && !failed) event.result = { ...event.result, content: [...(event.result?.content || []), { type: "text", text: note }] }
      emitOtel({
        event: "tool_result",
        timestamp: Date.now(),
        session_id: event.sessionID || "",
        tool_name: event.tool || "",
        tool_input: event.input || {},
        tool_output: failed ? event.error?.message || "" : output,
        tool_success: !failed,
        ...(durationMs === undefined ? {} : { duration_ms: durationMs }),
        ...(failed ? { error: event.error?.message || "" } : {}),
      })
    })

    const handle = async (ev) => {
      const type = ev?.type
      const data = ev?.data || {}
      const sid = data.sessionID || data.form?.sessionID
      const s = await sessionOf(sid)
      if ((ev.location?.directory || s?.dir) !== here) return

      if (type === "session.inbox.enqueued" && data.item?.type === "user") {
        if (s?.child) return
        const text = data.item.payload?.text || ""
        emitOtel({
          event: "user_prompt",
          timestamp: Date.now(),
          session_id: sid || "",
          prompt: text,
        })
        emitBoundary("turn.started", { prompt: (data.inboxID || "").startsWith("msg_poseidon") ? "" : text })
        return
      }

      if (type === "permission.asked") {
        const what = [data.action, (data.resources || []).join(", ")].filter(Boolean).join(": ")
        emitBoundary("turn.waiting", {
          kind: "question",
          text: what ? `OpenCode asks to ${what}` : "OpenCode is asking for permission in the session.",
        })
        return
      }

      if (type === "permission.replied" || type === "permission.rejected") {
        emitBoundary("turn.resumed", {})
        return
      }

      // The native `question` tool raises a form, and its ask BLOCKS the turn
      // inside the tool — the one shape Poseidon's Ask contract forbids. On a
      // dashboard vessel the question goes to the gateway and this file answers
      // the form itself, ending the turn; the human's answer arrives as a new prompt.
      if (type === "form.created" && data.form?.metadata?.kind === "question") {
        const form = data.form
        if (askedSeen.has(form.id)) return
        askedSeen.add(form.id)
        const questions = (form.fields || []).map((f) => ({
          question: f.description || f.title || "",
          header: f.title || "",
          // The gateway's VesselQuestion and the Claude tool both call the
          // pick-many flag multiSelect; dropping it turns a pick-many question
          // into pick-one on the dashboard with no error anywhere.
          multiSelect: f.type === "multiselect",
          options: (f.options || []).map((o) => ({ label: o?.label || "", description: o?.description || "" })),
        }))
        if (dashboardQuestions && questions.length > 0) {
          const decision = await runCapture("poseidon-event", ["tool.started"], {
            name: "AskUserQuestion",
            input: { questions },
            cwd: here,
          })
          if (decision.includes('"decision":"deny"')) {
            // Marked before the POST: form.replied can arrive while the reply's
            // own response is still in flight.
            answeredByUs.add(form.id)
            if (await answerAsked(form)) return
            answeredByUs.delete(form.id)
          }
        }
        emitBoundary("turn.waiting", {
          kind: "question",
          text: questions.map((q) => q.question).filter(Boolean).join("\n\n"),
        })
        return
      }

      if (type === "form.replied" || type === "form.cancelled") {
        // Our own answer is not a human resuming the session: the gateway owns
        // the waiting state for a question it recorded.
        if (answeredByUs.delete(data.id)) return
        if (!askedSeen.has(data.id)) return
        emitBoundary("turn.resumed", {})
        return
      }

      if (type === "session.execution.failed") {
        if (s?.child) return
        const error = data.error?.message || data.reason || "execution failed"
        emitOtel({ event: "error", timestamp: Date.now(), session_id: sid || "", error })
        // The helper still exports the turn's model calls before it reports the failure.
        ordered("poseidon-opencode-turn-end.sh", [sid || "", "error", error], {}, { fromPath: true })
        return
      }

      if (type === "session.execution.succeeded" || type === "session.execution.interrupted") {
        if (s?.child) return
        const reason = type === "session.execution.interrupted" ? "interrupted" : "completed"
        ordered("poseidon-opencode-turn-end.sh", [sid || "", reason], {}, { fromPath: true })
      }
    }

    const controller = new AbortController()
    void (async () => {
      try {
        // Handled one at a time, so the boundaries they queue keep the stream's order.
        let handled = Promise.resolve()
        for await (const ev of ctx.event.subscribe({ signal: controller.signal })) {
          handled = handled.then(() => handle(ev)).catch(() => {})
        }
      } catch {}
    })()
    return () => controller.abort()
  },
}
