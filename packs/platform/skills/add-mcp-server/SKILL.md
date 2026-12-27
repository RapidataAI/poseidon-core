---
name: add-mcp-server
description: Add a custom MCP server by command, API key or OAuth. Use for "add the X MCP server".
---

# Add an MCP server

A server is one pack file, `mcp/<id>.yaml`, published with `skills/manage-packs/` as a proposal the person
approves. Put it in their **personal pack first**, and in the org pack only once it works for them. The id names
its tools (`mcp__<id>__…`), so choose it once.

- **Never paste a key into the file.** Save it with `skills/manage-secrets/` and reference it as `${VAR}`.
- **An org OAuth client's secret never goes in `manage-secrets`**, which would put it in every vessel. Only the
  gateway may hold it (see "An org OAuth client").
- **A vessel never runs an OAuth flow.** The person connects in their browser, and the gateway keeps the grant.
- **Changing a server's `url` voids every grant made for it:** each person has to connect again.

## 1. Pick the kind

| The server… | You ship |
|---|---|
| runs as a command, or takes a static key | the pack file and the key as a secret |
| is OAuth, and its issuer has a `registration_endpoint` or `client_id_metadata_document_supported: true` | the pack file; each person connects in Settings → MCP servers |
| is OAuth with neither | the pack file and an org OAuth client; each person connects once that is deployed |

```bash
MCP=https://drivemcp.googleapis.com/mcp/v1self
# Path-inserted metadata first; if that is missing, try the origin's own /.well-known/oauth-protected-resource.
curl -s "$(printf '%s' "$MCP" | sed -E 's#^(https://[^/]+)(/.*)?$#\1/.well-known/oauth-protected-resource\2#')" | jq .
ISSUER=https://accounts.google.com            # authorization_servers[0], without a trailing slash
curl -s "$ISSUER/.well-known/oauth-authorization-server" | jq '{token_endpoint, registration_endpoint, client_id_metadata_document_supported}'
```

## 2. Write the file

A command or key-bearing server:

```yaml
command: npx -y @acme/mcp-server@1.4.0      # pin the version
env: {ACME_API_KEY: "${ACME_API_KEY}"}       # for a url: headers: {Authorization: "Bearer ${ACME_API_KEY}"}
requires: [ACME_API_KEY]                     # leaves the server out, instead of broken, while the key is unset
```

An OAuth server, here Google Drive read-only:

```yaml
url: https://drivemcp.googleapis.com/mcp/v1self   # not /mcp/v1, which asks for more confirmations the gateway cannot answer
auth: oauth
title: Google Drive
oauth:
  scopes: https://www.googleapis.com/auth/drive.readonly
  authorizeParams:          # without both, Google returns no refresh token and the connection dies in an hour
    access_type: offline
    prompt: consent
tools:
  allow: [search_, read_, get_, list_, download_]   # name prefixes; left out, every tool exists
```

- The endpoints are discovered from the url. Set `oauth.authorizeURL`, `tokenURL` or `registerURL` only when that fails.
- **Every tool the server does not annotate `readOnlyHint: true` is a write**, and its calls wait for the account
  owner's approval. The pack file cannot mark a tool as a read.
- `tools.unheld: [create_draft]` sends the named writes without approval. Use it only where the owner still controls
  the effect, such as a draft they send themselves. The names are exact and must be inside `tools.allow`.
- A changed `oauth.scopes` applies when the person next connects.

## 3. An org OAuth client

The org registers one app, and each person's grant stays their own. The console steps need a human, so ask for
them. The org pack may name the repos and the secret store.

1. A human creates the app at the provider, with the redirect URI `$POSEIDON_EXPOSED_BASE_URL/auth/mcp/callback`.
   Some providers, Google among them, refuse a non-public host; then use `https://<public host>/auth/mcp/callback`
   and set `oauthPublicRedirectURL` to exactly the same value.
2. The human stages the client secret in the deployment's secret store, never in a chat, and the infrastructure code
   mirrors it to the store the gateway's chart reads.
3. The deployment's Helm values name it. `tokenOrigin` is the origin of the `token_endpoint`, not the issuer:

   ```yaml
   modules:
     mcp:
       oauthClients:
         - tokenOrigin: https://oauth2.googleapis.com
           clientID: "<id>.apps.googleusercontent.com"
           clientSecretName: poseidon-google-oauth-client-secret
           clientSecretRemoteKey: poseidon-google-oauth-client-secret
       oauthPublicRedirectURL: https://<public host>/auth/mcp/callback
   ```

For Google Drive, the human also enrolls the project in the Drive MCP server's Developer Preview, sets the consent
screen to **Internal** with the scope above, and creates a **Web application** client.

## 4. Bring it into this session

1. After the proposal is approved, run `poseidon-init refresh`.
2. For an OAuth server, give the person this link, then end your turn:
   `$(printf '%s' "$POSEIDON_SESSION_URL" | cut -d/ -f1-3)/api/connections/<id>/connect`
3. New tools never appear during a turn, even when the person connects while you are working. End your turn with no
   background tasks running, and the session restarts with the tools.

Only chats the vessel's owner opened get an OAuth server's tools.

## When it fails

- Settings shows "no dynamic registration and no client in gateway config": the org client is not deployed yet.
- Tools fail with `invalid_scope` after connecting: the server also needs the scope of the API behind it. Add the one
  it names; the protected-resource metadata lists them under `scopes_supported`.
