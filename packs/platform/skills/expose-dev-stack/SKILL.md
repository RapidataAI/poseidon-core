---
name: expose-dev-stack
description: Serve a process from your vessel on a public URL or raw TCP port. Use for "give me a link to the running frontend", "expose this on a URL", or a Minecraft server, database or proxy someone connects to.
requires: exposures
---

# Expose something from your vessel on a public URL

This serves **one process in this pod, for now**. The vessel sleeps after 30 idle minutes by default, which kills the
process, and waking the session does not restart it. If the link must outlive an afternoon, or it needs a whole
backend, use whatever your org pack provides for that instead.

## Traps

- **Never bind 2375, 3000, 7681, 8930 or 8931.** They belong to the pod's own servers, and taking 8930 or 8931 breaks
  the recording server or the web editor without an error.
- **Don't point a frontend at a `localhost` API.** It works in your Playwright, but the user's browser looks for it on
  their own machine. Use a public URL.
- **Serve an API with `sso: false`.** A CORS preflight carries no cookies, so SSO rejects it before it reaches you.
- **You cannot pass SSO yourself.** Check the page on `http://localhost:<port>`.
- **A Next.js dev server refuses the session's host.** Add `allowedDevOrigins: ['**.<host>']` to `next.config`, where
  `<host>` is `$POSEIDON_EXPOSED_BASE_URL` without `https://`. It needs `**`: `*` matches one label, and session hosts
  have two (`app.<vessel>`). Commit it, since it only affects development. Vite already allows the host.
- **If the port is taken,** another chat on this vessel may be using it. Kill only a process you started; otherwise
  serve on a free port as below.

## Serve it

1. Start the server on the port your org pack names for a `POSEIDON_EXPOSED_URL_*` variable, or on any free port.
2. For a port of your own, publish it. It works within seconds, and `sso` defaults to `true`:

   ```bash
   poseidon-api /agent/expose -X POST -H "Content-Type: application/json" \
     -d '{"name":"mock","port":41234,"sso":true}' | jq -r .url
   poseidon-api "/agent/expose?name=mock" -X DELETE     # withdraw it
   ```

   The name has at most 16 characters. Posting an existing name moves it to the new port. No environment variable
   appears for it, so use the returned `url`.
3. Hand over the URL as a markdown link in the message that says the server is up.

`POSEIDON_EXPOSED_URL_CODE`, when set, is a web editor over `/data/workspace`: give it to a user who wants to read
or edit the files themselves.

## Anything that is not HTTP: raw TCP

For a game server, a database or SSH, add `"protocol":"tcp"`. The person points their normal client at your vessel's own
address, on the port the server really uses; the answer's `url` holds both, as `tcp://<vessel>.<domain>:<port>`.

```bash
poseidon-api /agent/expose -X POST -H "Content-Type: application/json" \
  -d '{"name":"mc","port":25565,"protocol":"tcp"}' | jq -r .url
```

- **Hand it over once the name leads to this pod,** usually within two minutes, and check again after each wake:
  `timeout 300 sh -c 'until getent hosts <vessel>.<domain> | grep -qw "$(hostname -i)"; do sleep 15; done'`. You cannot
  connect to that address yourself, so test the server on `localhost`.
- **Nothing checks who connects.** Serve only something with its own login or fine to share, and say so.
- **Listen on `0.0.0.0`,** not `127.0.0.1`, on port 1024 or above.
- **An open connection does not keep the vessel awake,** and connecting does not wake it. For a play session, run the
  keepalive loop below. After a wake, start the server again; the address stays the same.
- A `400` naming `vessel.tcp` means this deployment has none.

## Move Next's cache off `/data` first

Turbopack's cache can pass 1.5 GiB and fill the default disk. Before `next dev`, run this in the app's directory:

```bash
c=/tmp/next-cache/$(basename "$PWD")
for d in .next/cache .next/dev/cache; do
  mkdir -p "$c/${d//\//-}" "$(dirname "$d")"
  [ -L "$d" ] || { rm -rf "$d"; ln -s "$c/${d//\//-}" "$d"; }
done
```

## Keep the link alive only when asked

For a quick look, do nothing: tell the user the link stops when the session goes idle. When they need it for a
known time, such as a demo, ping for that long and then let the vessel sleep:

```bash
for i in $(seq 9); do     # about 3 hours
  poseidon-api /agent/keepalive -X POST -H "Content-Type: application/json" -d '{}'
  sleep 1200
done &
```
