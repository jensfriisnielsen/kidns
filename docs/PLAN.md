# kidns — remaining work (continuation plan)

Written 2026-11-26 as a hand-off. Read this first when resuming; it says what is
already merged, what is sitting locally, what is blocked on a human, and the
concrete next slices in order.

## Where things stand

### Merged and live

| what | where | commit |
| --- | --- | --- |
| Git-mirrored policy state (schema v1, `export/import/sync`, `--git-state-*`) | kidns `master` | `5ab554f` |
| Embedded read-only web UI (templates + htmx, login/logout, overview/profiles/devices/activity) | kidns `master` | `26be511` |
| mon: optional state mirror to `friis/dns` (`mon.kidnsStateSync`, off by default) | friis/mon `master` | PR #32 |
| mon: glue UI served at `kidns.jaoa.dk` (Traefik file provider + firewall rule) | friis/mon `master` | PR #33 (`6ffe242`) |
| people, roles, sign-in identity, source-IP tracking, `kidns passwd` | kidns `master` | `84490ee` |
| OIDC single sign-on, group roles, first-login provisioning | kidns `master` | `a5a3fd0` |
| **Devices editable in the web UI** (add / rename / change profile / set owner / delete; admin-only, per-session CSRF, immediate Technitium push) | kidns `master` | `611ddbc` |
| **Roles editable in the People page** (admin-only select + Save, per-session CSRF; default role `user`; a change lands on the person's next sign-in) | `feat/users-roles-ui` (local, unpushed) | this branch |

Everything above except the last row is on `master`. The role-editing work sits on the
local branch `feat/users-roles-ui` (unpushed), which also carries this plan document;
jaoa pushes.

### Merged but NOT yet switched on in production

The OIDC code is merged, but no client exists and no secret is set, so the live
service still signs people in with local passwords.

- `84490ee` — people/roles/sign-in identity/source-IP tracking: `users` table,
  sessions carry who is signed in, login records the source address (our networks
  only) and adopts it as that person's device, People page, `kidns passwd`,
  `users` + device owners round-trip through the state document.
- `a5a3fd0` — OIDC single sign-on: authorization-code flow, roles from IdP groups,
  first-login provisioning, default profile, anti-rebinding guard. Adds
  `github.com/coreos/go-oidc/v3` + `golang.org/x/oauth2` (raises the module's Go
  floor to **1.26**; vendorHash updated).

Verified: `go test -count=1 ./...` green, including a full authorization-code flow
against a fake identity provider (real discovery, RS256 verification, claim
mapping, admin-by-group, no duplicate on re-login, rebinding refusal);
`nix build .#kidns` builds and the binary runs.

### Human gates still open

1. **Keycloak is back** (`auth.jaoa.dk`, host `pisistence`, `friis/infra`) and the
   client is created (see Phase 3b). The realm is `jaoa`.
2. **Secret added**: `OIDC_CLIENT_SECRET` is now in the `kidns-glue-env` sops secret
   (friis/mon `master`, "Added client secret").
3. **mon still runs the older kidns binary** until its flake input is bumped (step 2
   of the checklist), so the live `kidns.jaoa.dk` does not yet serve a UI, and the
   `mon.kidnsOIDC` wiring (Phase 3b) needs a NixOS activation to take effect.

## Resume checklist (do these in order)

```bash
# 0. toolchain (no system go; the devshell provides it)
export PATH="$(nix develop ~/git/kidns -c sh -c 'echo $PATH'):/usr/bin:/bin"
cd ~/git/kidns/kidns && go build ./... && go vet ./... && go test -count=1 ./...

# 1. push this document (kidns master is 1 commit ahead of origin; the code it
#    describes is already merged)

# 2. bump mon's kidns input so the new binary is deployed
#    in a mon worktree off latest master:
#      nix flake lock --update-input kidns
#    (hosts/mon/** changes need a NixOS activation, not just the CI rsync)

# 3. merge the mon.kidnsOIDC PR (Phase 3b) and deploy; the secret is already set
```

## Phase 3b — finish SSO on mon

Keycloak client (realm `jaoa`) — **created**, client id `kidns.jaoa.dk`:

- confidential (public client **off**), standard flow **on**, direct access grants **off**
- valid redirect URI: `https://kidns.jaoa.dk/auth/callback`
- web origin: `https://kidns.jaoa.dk`
- **no Group Membership mapper** (deliberate): roles are managed in the People page
  instead, so `GLUE_OIDC_ADMIN_GROUP` is left empty and every SSO user provisions as
  `user`. Add the mapper + a `kidns-admin` group only if you want the IdP to drive
  admin too.
- issuer is `https://auth.jaoa.dk/realms/jaoa` (the new canonical host; the old
  `auth.ts.jaoa.dk` still serves the same realm).

Then:

1. ~~add `OIDC_CLIENT_SECRET=<value>` to the **existing** `kidns-glue-env` secret~~
   **DONE** (friis/mon `master`);
2. wire it in `hosts/mon/kidns.nix`. **DONE, module side**: `services.kidns-glue.oidc` is
   now a modeled option group in `nixos/modules/glue.nix` - `enable`, `issuer`, `clientId`,
   `redirectUrl`, `adminGroup`, `defaultProfile`, and the secret as either `clientSecret`
   (literal env `GLUE_OIDC_CLIENT_SECRET`) or `clientSecretFile` (a file, handed over via
   systemd LoadCredential, surfaced as `GLUE_OIDC_CLIENT_SECRET_PATH`; preferred, e.g. a
   sops secret). mon keeps only a thin host gate (`mon.kidnsOIDC.enable`) and sets the
   values on `services.kidns-glue.oidc`. **Ordering caveat**: mon can only reference these
   options after its kidns flake input is bumped to a rev that has them, so the mon change
   follows the kidns push + flake bump.
3. verify with `nix eval --json '.#nixosConfigurations.mon.config.systemd.services.kidns-glue.environment'`
   in both the disabled and enabled states (synthetic extra module), as done for
   `gitState`.

Decide then: which profile new SSO users get by default
(`--oidc-default-profile`), and whether the shared password stays enabled as
break-glass (recommended - yes).

## Phase 2b/5 — UI editing (the "much simpler than Technitium" goal)

The UI is read-only today; the API already supports all of it. Slice in this order,
each independently deployable:

1. ~~**Devices**~~ **DONE** (merged, `611ddbc`): an "Add device" form and per-row
   inline editing (a profile select+Save, plus rename/IP/MAC/owner/delete behind an
   "Edit" disclosure). Admin-only, with a per-session CSRF token on every mutating
   form; a successful POST 303s back to `/devices`, a rejected one re-renders with an
   inline banner and the values you typed. Writes push to Technitium immediately
   (device mapping + `ApplyNow`); the background tick is the safety net.
2. ~~**Roles**~~ **DONE** on `feat/users-roles-ui`: a role select + Save per row on the
   People page (`POST /users/{id}/role`), admin-only and CSRF-protected. New users
   default to `user`; only an admin can grant `admin`. This is the primary way roles
   are managed now that the Keycloak client ships without a groups mapper - the OIDC
   group path still works if a `groups` claim is present, but it only decides the role
   at first provisioning (an existing user's role is never recomputed on later logins,
   so a UI change sticks). The admin/CSRF gates now render a shared `forbidden` page
   instead of the devices page.
3. **Profiles**: create/edit name/description/unrestricted, tick which named
   blocklists and allowlists apply, edit custom allow/block domains.
4. **Schedules**: a weekly grid editor (day x window). The store only keeps
   per-day `start_time`/`end_time` rows and rejects `start >= end`, so **overnight
   windows (e.g. 21:00-06:00) are not representable** - either split them across
   two rows at write time or relax the rule; decide before building the editor.
5. **Kill switch + temporary overrides** ("pause for 1 hour") - highest-value
   household feature and a small form.
6. **Mobile polish**: the tables are the weak point; consider card layout under
   ~640px.

Keep forms plain POST + redirect (a successful POST should redirect, so refresh
does not resubmit); htmx is only needed for inline partials.

## Phase 4 — device discovery

- "Adopt discovered device" button: list clients seen recently in Technitium's
  query log with unknowns highlighted. The alerter already reads that log
  (`internal/technitium/logs.go`), so the data path exists.
- Technitium does **not** run DHCP here, so MAC cannot be resolved to an address:
  MAC stays a label. If MAC ever needs to drive profiles, it means reading the
  router's lease table - a separate project.

## Known gaps worth fixing when convenient

- **Sessions are in-memory**, so a restart signs everyone out (SSO users just
  re-login silently; local users must retype). Persisting sessions in SQLite is a
  small, self-contained change.
- **Password hashing is a plain SHA-256** compare. Fine behind the tailnet for a
  household; swap in `golang.org/x/crypto/bcrypt` when convenient.
- **Allowlist URLs are stored but not expanded**: Technitium's Advanced Blocking
  has no allow-list-URL field, so those lists need fetching + materialising into
  literal `allowed` domains (the scheduler already splits blocklist URLs vs
  domains; allowlist URLs are the missing half).
- **`kidns-glue-env` dotenv values must not be quoted** (the service sends them
  verbatim) - a past outage; keep the `STATE_GIT_CREDENTIALS` / `OIDC_CLIENT_SECRET`
  values bare.
- The OIDC client secret is read from the credentials file as `OIDC_CLIENT_SECRET`;
  never pass it on the argv (`ps`-visible).

## Facts that cost time to work out (don't rediscover)

- **kidns layout**: Go module root is the `kidns/` subdirectory of the repo, not
  the repo root. The flake's `buildGoModule` uses `lib.cleanSource ../kidns`.
- **`nix build` only sees files in the git index** - `git add -A` before building,
  or it fails with "no required module provides package ...".
- **vendorHash**: after any go.mod change, set `vendorHash = lib.fakeHash;`, build,
  read the `got:` value, and put it back.
- **mon's glue service runs on the HOST**, not in the podman stack, so it cannot
  carry Traefik docker-provider labels; it is routed with the file provider
  (`monitoring/traefik/dynamic/kidns.yml`) to `http://host.containers.internal:8080`.
- **Container -> host traffic is firewalled** (only `tailscale0` is trusted), hence
  `iifname "podman*" tcp dport 8080 accept` in `hosts/mon/kidns.nix`. Proven by
  contrast: the same probe to port 22 connects (allowed), to 8080 times out.
- **Two deploy tracks in friis/mon**: `monitoring/**` ships via CI; `hosts/mon/**`
  and sops changes only take effect on a NixOS activation (`system.autoUpgrade`,
  hourly on mon, or a manual `nixos-rebuild`).
- **The shared password is the break-glass admin identity**, so an IdP outage can
  never lock the household out of its own DNS.
- **Web UI writes are admin-only and CSRF-protected.** `auth.Session` carries a
  per-session `CSRF` token; `render()` sets `CanEdit` (admin) on every page; mutating
  routes chain `requireAdmin(requireCSRF(handler))`. Mutations call the store and then
  sync Technitium best-effort (`syncDevice`: Set/RemoveDeviceMapping + `sched.ApplyNow`)
  - the store is the source of truth, a Technitium hiccup must not lose a save.
- **The default scheduler tick is 1m** (was 30s), in `config.go`, `nixos/modules/glue.nix`
  and the README. Edits apply immediately; the tick only catches time-driven transitions
  (window boundaries, override/kill-switch expiry), so a boundary can flip up to a minute
  late - deliberately accepted.

## Conventions

- kidns is jaoa's repo on GitHub: develop locally, commit on a feature branch,
  jaoa pushes. Never push.
- friis/mon is jaoa's code repo: changes go via a **fork + PR** from
  `hermes-walnut`, never a direct push, and never deploy before the merge.
- `friis/dns` is the git-mirrored state repo; keep it **private** (device names,
  MACs and addresses live in it).
