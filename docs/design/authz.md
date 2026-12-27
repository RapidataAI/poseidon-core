# Platform roles (authz)

Who may book compute — spawn a vessel, launch approved work into one, reassign it, approve a
write run, manage the shared model key — and who is an admin. What code can land is not
decided here: that stays with GitHub and the assignee's own token.

Code: `gateway/internal/authz` (policy, `Service`), `pkg/moduleapi/authz.go` (the contract modules
see), `gateway/server/authz.go` (the admin list).

## The model

A person holds the roles role bindings give them (below), plus `admin` when Helm lists them. Nothing
else grants a role: there is no default role, and nothing reads a role stored on the person. Three
roles are built in and ranked:

| Role | Holds |
| --- | --- |
| `admin` | every permission, always, including core's admin-default ones (below) |
| `member` | every permission whose default role is member or viewer: spawning, launching, assigning and approving runs, and each module's own (below) |
| `viewer` | none of core's: read-only access (cannot start chats, spawn vessels, or approve runs) |

A capability passes on the highest built-in role held, so a `member` binding lifts a `viewer` one. A person
holding no role sees the no-access page, and API and session routes answer 403.

Core's permissions (`authz.CorePermissions`): spawning, launching, assigning and approving runs need
`member`; the shared key, everyone's roles on Settings › Access (`core.manage-members`), org secrets (`core.manage-secrets`),
maintenance (`core.manage-maintenance`, which also lets a person work through it), the org pack and its
proposals (`core.manage-org-pack`), a module's settings (`core.manage-module-settings`, scoped by module id) and opening, searching and reading anyone's chats and inbox
(`core.open-any-chat`) need `admin`. Every one of those checks is `Service.Can` on the named permission,
so a role can grant one without making an admin; `packs.Store.CanPublish` and the maintenance switch reach the
same `Service` (`packs.Store.Permits`). Nothing asks whether a person is an admin: an admin-only action is a
permission whose default role is admin.

## Admins set in Helm

`gateway.authz.admins` (`POSEIDON_ADMINS`) is the way back in: a listed email is an admin with no binding and no
IdP group. The list is compiled into every `Policy` and lives only in memory, so removing an email takes admin away
at the next start, and nothing about it is stored. Under local sign-in (`gateway.localAuth`, the quickstart) its one
person joins the list. With `POSEIDON_AUTH_DISABLED=true` there is nobody to list: a request with no user is an
admin (`Service.AuthDisabled`). Settings › Access shows each person's grants (`authz.Service.Explain`): `helm` or a
`binding` with its name or group. Nothing keeps a last admin: an empty list and no admin binding leaves none.

## Failing closed

| Situation | `Can` |
| --- | --- |
| person lookup errors (database down, timeout) | **refused** |
| no user id | refused; admin only with auth disabled |
| policy not compiled yet | **refused** |
| capability no one registered | refused |

A database blip refuses everyone for its duration, Helm admins included: an outage never opens a check. The
gateway refuses to start without `DATABASE_URL`.

Each replica keeps a person's email and groups for five seconds (`authz.SubjectCache`), so the access gate,
`/auth/verify` and one page's capability checks share one read. A failed read is never kept, and a groups sync
clears the replica that made it; another replica answers from its copy for at most those five seconds.

## IdP groups

`POSEIDON_OIDC_GROUPS_CLAIM` (Helm `gateway.oidc.groupsClaim`) names the claim listing a person's groups: a
top-level name first (`groups`, or a namespaced `https://example.com/groups`), else a dotted path
(`realm_access.roles`); read from userinfo when the ID token lacks it. The groups are stored for bindings to match
(below). The login is refused when the claim cannot be read (userinfo fails or does not parse), is malformed (an
object, or a list with a non-string entry) or the write fails; a claim read and absent or empty is no groups. An
Entra ID token over its group limit names the claim in `_claim_names` instead of carrying it; that login is
refused, so emit the groups you bind in a custom claim.

## Permissions

Every action the policy decides is a permission named `<module id>.<name>`; core's own are
`core.*` (`authz.CorePermissions`). A module declares its own in `Manifest.Permissions`:

```go
Permissions: []moduleapi.PermissionRule{
	{Permission: "example.export", Title: "Export everything", DefaultRole: moduleapi.RoleMember},
	{Permission: "example.publish", Title: "Publish to a target", DefaultRole: moduleapi.RoleMember, Scoped: true},
},
Access: moduleapi.Access{View: moduleapi.RoleViewer},
```

and checks `h.Authz().Can(ctx, userID, "example.export")`, or `CanOn(ctx, userID, "example.publish", target)`
for a scoped one. Every module also holds an implicit `<id>.view` whose default role is `Access.View`
(viewer when empty). The name starts with the module id, so it never collides with core's or another
module's (`Manifest.Validate`). A built-in role holds a permission whose default role it reaches; a custom
role holds what its rules name (below).

The gateway builds one catalog at start from core's permissions and every enabled module's
(`authz.BuildCatalog`); `GET /api/access/catalog` lists it as `[{permission, module, title, defaultRole, scoped}]`.

The module host registers each enabled module's permissions on the `authz.Service` it hands modules, before
any module provisions (`modhost.declareCapabilities`); a switched-off module's are unknown, so refused. A
module that fails during `Provision` keeps them, but none of its routes serve. An admin passes every permission.

`Manifest.Capabilities` (`CapabilityRule` with a `MinRole` or an `Allow` over the resolved roles) is the
deprecated spelling and still works; the catalog lists each with its `MinRole` as its default role, admin
for an `Allow`.

## Roles and bindings

Two custom resources in the gateway's namespace (`api/v1alpha1/poseidonrole_types.go`), kept in git:

| Kind | Holds |
| --- | --- |
| `PoseidonRole` | `rules: [{permissions, resources}]`; a permission is a catalog name or `<prefix>.*`; no resources = every resource, and a wildcard with resources covers only the scoped permissions it matches |
| `PoseidonRoleBinding` | `roleRef` (a `PoseidonRole` or built-in `admin`, `member`, `viewer`) and `subjects` (`User` by email, `Group` by a value of the groups claim) |

Every replica watches both into memory (`authz.Watch`) and compiles them against the catalog (`authz.Compile`)
into one `Policy` with the Helm admins, swapped whole on each change; a check reads it and the person's email and
stored groups, nothing else.
The gateway does not serve until the first policy compiled. A role naming an unknown permission, putting
resources on a permission not checked on one, or taking a built-in name grants nothing; so does a binding to a
role that does not exist (`Catalog.ValidateRole`, `ValidateBinding`). Settings › Access shows each with why.

Those checks run in four places, all calling the same two functions:

| Layer | When | On failure |
| --- | --- | --- |
| CRD schema + CEL (shape, ≤ 200 rules, subject kind) | apply | apply refused |
| `poseidon-gateway authz lint [--modules a,b] [--restricted JSON] <dir>` | the deployment repo's CI | exit 1, one line per problem: `file: kind/name: code: field: message` |
| Admission webhook `POST /authz/admit` on :9443 (`authz/admit`), `failurePolicy: Fail` | apply, before storing | denied with the code and field |
| `Ready` condition, written by the leader (`authz.WriteStatusWhileLeading`) | every change and start | `Ready=False`, reason the code; the role grants nothing |

The webhook is on when Helm sets `gateway.authz.webhook.certManagerIssuer` (cert-manager signs the serving
certificate and injects the CA) or `caBundle` (with the certificate in `secretName`). It reads a binding's role
from the API server, not the informer, so a role applied just before its binding is found. While no gateway
answers, role changes wait; nothing else goes through the webhook. Lint with `--modules` set to the
deployment's enabled modules: a module switched off there leaves its permissions unknown.

A binding gives its role to a `User` by email and to a `Group` by a stored group of the person's.

**Groups** are stored per person (`users.idp_groups`, `idp_groups_at`) at login and at every session re-check
(`OIDC_SESSION_REVALIDATE_INTERVAL`), from the fresh ID token, else userinfo; a re-check that cannot read
them keeps the stored ones, and one whose sign-in requested fewer scopes than the gateway requests now ends the
session so the next sign-in grants them. A check with no session behind it (a chat channel, a running vessel) honours
stored groups for `OIDC_SESSION_MAX_LIFETIME` after their last sync, then none.

**Restricted resources.** `POSEIDON_AUTHZ_RESTRICTED` (Helm `gateway.authz.restricted`) maps a scoped
permission to resources built-in `member` and `viewer` do not cover; only `admin` and a role rule naming
them do. `CanOn(p, "")` passes on a rule granting `p` on any resource. `Resources` says `all` only when no
rule narrows `p`; a built-in role on a permission with restricted resources answers `all: false` with no
names, so a module asks `CanOn` per resource.

**Write runs.** `write-runs.use` (default member) is checked on every capability a run asks for, for the run's
author, at propose, approve and start, whatever credential backs it.

| API | Answers |
| --- | --- |
| `GET /api/access/roles` | `[{name, builtin, rules, ready, reason}]`, built-ins first |
| `GET /api/access/bindings` | `[{name, roleRef, subjects, ready, reason}]` |
| `GET /api/access/people?email=` | `[{email, roles: [{role, source, via}], groups, groupsAt}]`, `source` `helm` or `binding`; everyone needs `core.manage-members`, yourself does not. The list leaves out people with no role whose groups are older than `OIDC_SESSION_MAX_LIFETIME` or never synced: user rows outlive people who left, since their chats and vessels point at them. `?email=` still finds them |

## Module routes

The module host checks every dashboard, page and agent route before its handler (`moduleapi.Manifest.RequirePermission`, applied where routes register;
a host given no policy refuses): the permission `Manifest.Access.Routes` names for its pattern, else `<id>.view`;
on the agent surface it checks the vessel's owner. A refusal is `403 permission_denied`. An `Access.Routes` key
must be a dashboard, page or agent pattern the module registers, or the module fails to mount; its value must be a
permission the module declares. Sidecar and public routes gate themselves. Core checks `<id>.view` too before a
module's session and chat actions, its session lister, card texts, logins and restart reasons, its session
(full and summary), chat and credentials overlays, its inbox buckets and its navigation badges. `/api/auth/user` lists `hiddenModules`, the running modules the person lacks
`<id>.view` on, and the dashboard leaves their pages out of every navigation surface.

## Upgrading

A role stored on the person, the old default role and the old group mapping grant nothing. Before deploying, bind
the groups the old mapping named and everyone who held a stored role, and keep yourself in `gateway.authz.admins`
(helm/poseidon/UPGRADING.md); anyone left unbound sees the no-access page. Migration 156 drops the stored column:
upgrade through the release that stopped reading it, or an older replica fails mid-rollout.
