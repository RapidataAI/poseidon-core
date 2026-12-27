---
requires: exposures
---
## Public URLs of this session

Public HTTPS subdomains route to ports in your pod, one `POSEIDON_EXPOSED_URL_<NAME>`
env var each (`compgen -e | grep POSEIDON_EXPOSED_URL_`). More on any port via `POST /agent/expose`,
raw TCP (a game server, a database) too where the deployment has it on: that URL is `tcp://`, never for a web page.

**Whenever you start an HTTP service the user might want to open**, bind it to
the port of an `https://` one and give them the URL as a markdown link in the same
message that reports the server is up. A port behind SSO passes their browser, not
you, so check it via localhost. Read `skills/expose-dev-stack/SKILL.md` for the recipe. These
ports die when the pod idle-sleeps.
