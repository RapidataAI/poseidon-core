# Identity and attribution

Who a request belongs to, whose credential pays for the model, and whose name a PR goes out under. Read before touching `gateway/internal/identity`, `gateway/internal/auth`, `usercreds` or `/agent/pr/open`.

## A person is a users.id; every account they use is linked to it

- **`users.id` is the person.** Sessions (`auth_sessions.user_id`), vessels (`spec.ownerID`), chats,
  credentials and every ownership check key on it. An email is a contact attribute that can change
  hands, never a key: `users.email` is normalized once (ASCII, lower-cased, `moduleapi.NormalizeEmail`)
  and only finds someone to name or notify. `users.handle` is the person's immutable slug in URLs and
  storage names (the dump's prefix); a person who existed before kept their email as handle.
- **Every account is linked by proof of both sides, never by an email match.** `user_identities`
  holds `(kind, issuer, external_id) → user_id`, one account of a kind and issuer per person:
  - the sign-in (`kind = oidc`, the issuer URL and `sub`) links at sign-in (`identity.Store.SignIn`);
  - a module's OAuth connect (GitHub: the numeric account id) links with `Users.Link` on a request the
    person is signed in to;
  - a channel that knows only its platform's id (Google Chat's `users/{id}`) takes a link code: the
    person draws one signed in (Settings › You, `POST /api/user/accounts/codes`: 8 characters, 10 minutes,
    single use, hashed at rest) and sends `link <code>` from that account; the channel calls
    `Users.RedeemLinkCode`, which spends the code even when the link is refused. Proof runs from the
    signed-in session to the channel, never the other way: a URL a channel hands out would let a stranger
    phish someone into claiming the stranger's account. Settings › You lists and unlinks (`/api/user/accounts`).
  A channel resolves its sender with `Users.ByIdentity`; nobody linked means it acts for nobody.
- **Sign-in never inherits someone else.** `SignIn` finds the person by subject first and refreshes
  their email (a rename keeps everything). A new subject may claim an existing person only while that
  person has no sign-in of this issuer yet — a row a module created by email (`Users.Ensure`) or one
  from before subjects were recorded; a person already bound to another subject refuses the login
  (`ErrEmailBound`), so a recycled address starts nobody's session. The IdP must say the email is
  verified (`email_verified` in the ID token, else UserInfo); `gateway.oidc.trustUnverifiedEmail` is the
  deliberate opt-out for an IdP that never sends the claim; an unverified email still never claims an
  existing person (`ErrEmailUnverified`), it only signs in by subject or makes a new one; it can still take
  an address nobody holds yet, so turn it on only for an IdP whose emails users cannot set.
- **Credentials follow the person, and there is no shared one.** Webhook and Chat vessels attach
  their owner's per-person Claude credential (the `claude` module's mounts hook over
  `agents.Registry.MountAll`), so the model runs on their billing and the vessel shows in their lists.
  Git runs on installation tokens the gateway mints per vessel (docs/design/model-and-credentials.md),
  and every spawn path refuses an owner with no registered Claude credential
  (`vessel.ErrNoUserCredentials`, a 428 on HTTP surfaces). There is no toggle to fall back.
- **Pull requests are opened as the human.** Commits go out as the App's bot (`<slug>[bot]`, or
  `vcs.gitAuthor`) with the human as Co-Authored-By; the vessel posts title/body/branch to
  `/agent/pr/open` and the gateway creates the PR server-side with the person's stored VCS credential,
  never mounted into the pod. The repo must sit under `vcs.allowedNamespaces` or under the person's own
  VCS login as resolved at connect time; anything else is a 403. An owner with no working credential
  gets a 428 `github_not_connected`, and the agent asks them to connect instead of opening the PR
  another way. The gateway appends a `🔗 Session:` line linking the vessel's chat to a PR on a private repository (never a public one, which would leak the internal host; the response names the line in `bodyAppended`) and logs the open as
  `event` = `pr.opened` (title, head, base, draft, harness), since a tool call's input is truncated in agent
  telemetry. Core opens PRs only; editing one, if a deployment offers it, is a module's
  route. A vessel never merges: a person merges, by hand or through a module that merges as them. The
  credential is a GitHub App user-to-server grant taken
  by Connect in Settings; its access token is refreshed on read, rotating the refresh token before the
  caller gets a token. The flow's `state` is an HMAC over the signed-in person, so a rollout never
  strands a live handshake. "The human" is always the vessel's owner. The calling chat (`X-Poseidon-Session`
  or the body's `sessionKey`, refused when they differ) only decides whether the PR may open: it counts
  only when the calling vessel registered it (`chatSourceKey`); on a private vessel a chat someone else
  started is refused (403), and on a shared vessel it opens as a draft under the owner's account, gated by
  the shared-vessel policy.
- **GitHub text reaches a vessel only from a trusted actor.** Poseidon opens PRs on public repos,
  and a vessel may hold production read access and holds the bot's token, so a stranger's comment is a prompt
  injection. A mention, an inline-thread reply, a review or a summon passes only from the repo's
  `OWNER`/`MEMBER`/`COLLABORATOR` (`author_association`), a linked person, or a member of
  the first `POSEIDON_VCS_ALLOWED_NAMESPACES` entry; everything else is dropped with a log line (`webhook.Trusted`, applied by
  the webhook and by `prsync` before anything reaches the VCS bus). An app's text never passes.
  A summon from an account nobody linked starts nothing: its vessel would have no owner.

## Who may sign in

The IdP decides, not Poseidon. Core's `/auth/callback` redeems the code (PKCE), verifies the ID
token against the configured issuer and its nonce, and reads the person from its claims or UserInfo.
Any gate on who may use Poseidon is the IdP's: when it answers `access_denied`, the callback shows
the no-access page (`auth.noAccess`). A gate keyed on the client id disappears when `oidc.clientID`
is renamed.

## Browser sessions

The session cookie holds a random token; the person behind it lives in `auth_sessions` (SHA-256 of
the token, never the token). Every lifetime is a Helm value under `gateway.oidc.session`:

| Value (env) | Default | Ends the session when |
|---|---|---|
| `maxLifetime` (`OIDC_SESSION_MAX_LIFETIME`) | 7d | this long after login |
| `maxInactiveLifetime` (`OIDC_SESSION_MAX_INACTIVE_LIFETIME`) | 3d | no dashboard request rotated it for this long |
| `rotationInterval` (`OIDC_SESSION_ROTATION_INTERVAL`) | 10m | — the token is replaced; the old one works for 1 more minute |
| `revalidateInterval` (`OIDC_SESSION_REVALIDATE_INTERVAL`) | 5m | the IdP refuses the refresh (`access_denied`, `invalid_grant`) |
| `revalidateGrace` (`OIDC_SESSION_REVALIDATE_GRACE`) | 1h | the IdP hasn't confirmed it for this long |

The IdP re-check runs on its own clock rather than when the access token expires, so the revocation
window is a Poseidon setting and not the IdP's token lifetime. It runs
on the leader replica only (`auth.Handler.RunRevalidation`): refresh tokens rotate, and two replicas
redeeming the same one would have the IdP revoke both. Rotation happens on dashboard requests only;
`/auth/verify` and the dump read the session without touching it. With `useRefreshToken: false`, or an
IdP that issues no refresh token, a session lasts `revalidateGrace`. Logout deletes the row, and
`DeleteEnded` prunes expired, idle, and past-`revalidateGrace` rows.

### How the gateway authenticates to the IdP

`gateway.oidc.clientAuth` picks the token-endpoint method; PKCE is used with all three. `none` is a
public client. `secret` sends `client_secret` (Secret `clientSecretName`) and is the option for an IdP
without workload federation. `assertion` sends the gateway's projected service-account token as a
jwt-bearer `client_assertion` (RFC 7523), re-read on every call. The IdP must trust that token for
the login client: a federation-credential entry on the IdP (cluster
issuer, `system:serviceaccount:poseidon:poseidon-gateway`, audience = the IdP's issuer), as for
`poseidon-session` and `poseidon-run`, and the client must be confidential. Flip the client and the
Helm value together: a public client refuses an assertion, and a confidential one refuses none.

