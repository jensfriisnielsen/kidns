# kidns — remaining work (continuation plan)

Written 2026-11-26 as a hand-off; last updated 2026-11-28. Read this first when
resuming; it says what is already merged, what is sitting locally, what is blocked on a
human, and the concrete next slices in order.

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
| **Roles editable in the People page** (admin-only select + Save, per-session CSRF; default role `user`; a change lands on the person's next sign-in) | kidns `master` | `1accf46` |
| **Modeled OIDC options** (`services.kidns-glue.oidc.*`, incl. `clientSecret` / `clientSecretFile` -> `GLUE_OIDC_CLIENT_SECRET` / `_PATH`) | kidns `master` | `272469a` |
| mon: OIDC wired via the modeled options (thin `mon.kidnsOIDC.enable` gate + values; kidns input bumped) | friis/mon `master` | PR #38 (`07cbc7f`) |
| **Profiles editable in the web UI** (create/edit/delete; name, description, unrestricted, ticked blocklists/allowlists, custom domains; admin-only + CSRF; slugged Technitium group fixed at creation; delete refused while devices are assigned) | kidns `master` | `cded9cf` |
| **Weekly schedule editor** (`/profiles/{id}/schedule`; day + two times per line, blank lines dropped) **and overnight windows** (a start after the end now wraps midnight - lockstep change in the API validator, the state schema and `scheduler.inScheduleWindow`) | kidns `master` | `9416510` |
| **Kill switch + temporary overrides in the UI** (overview form to pause everything for N minutes with a reason and resume; per-profile "pause for N minutes" / "resume now"; minutes capped at a week) | kidns `master` | `9416510` |
| mon: kidns input bumped to the editing-UI rev (`c7d5945`) | friis/mon `master` | PR #47 (`e33657a`) |

Everything above is on `master` in its repo. The three editing slices went in as kidns
`c7d5945` (jaoa pushed and merged the `feat/profiles-ui` branch), and mon's kidns input is
bumped on `friis/mon` master (PR #47, merged `e33657a`). mon swaps in the new binary on
its next `system.autoUpgrade` run (hourly).

**Sitting locally, unpushed** (the clone cannot fetch, so "origin" here is the last
fetched ref): `cab5848` (this plan's refresh) and `9b0e578` (the mobile polish) on
`master`, plus `cc40031` (device discovery) on `feat/device-discovery`, and the whole
**device-assignment / profile-ownership** slice on `feat/profile-owners` (see below), plus
the **Technitium Advanced Blocking client fix** on `feat/technitium-advanced-blocking`
(see below), plus the **state-mirror bootstrap fix** on `fix/gitstate-rwpath-optional`
(see below).
jaoa pushes and merges; nothing below is live until then.

### The state mirror's work tree must not gate the service (`fix/gitstate-rwpath-optional`, unpushed)

**Turning the mirror on took the whole glue service down.** `glue.nix` rendered
`ReadWritePaths=<gitState.directory>`, and the documented bootstrap - a host cloning the
work tree in the unit's `preStart` - necessarily creates that directory only AFTER
mount-namespace setup. systemd fails the ENTIRE start (`status=226/NAMESPACE ... <dir>:
No such file or directory`) when a `ReadWritePaths=` entry does not exist, so on mon the
first start after `mon.kidnsStateSync` was switched on began a permanent restart loop
(123 restarts in ~15 minutes) and `kidns.jaoa.dk` answered 502: the web UI and the REST
API went down with the mirror, not because of it.

Fixed by prefixing the entry with `-`, which makes systemd skip a missing path instead of
refusing to start; the service then comes up and the syncer reports the unusable work
tree once per tick. Verified in both directions on systemd 262 - the same missing path
exits `226/NAMESPACE` without the dash and `0/SUCCESS` with it, and a path that DOES
exist is still writable under `ProtectSystem=strict`. The rendered unit line is
`ReadWritePaths=-/var/lib/kidns-glue/state`. The VM test now turns the mirror on with no
work tree present and asserts the unit starts and keeps serving 8080.

### Technitium Advanced Blocking client — fixed (`feat/technitium-advanced-blocking`, unpushed)

**The glue could not write to Technitium at all.** On the live host every push failed
with `technitium request POST /api/apps/config/set: technitium API error: The given key
was not present in the dictionary`, so profiles, custom blocked domains and the
device→group mapping existed only in the SQLite store and never reached the resolver.
Three independent bugs, each confirmed against the live Advanced Blocking 11.2.1 app:

1. **The config is double-encoded.** `GET /api/apps/config/get` returns
   `{"status":"ok","response":{"config":"<the config as a JSON STRING>"}}`. The client
   unmarshalled the whole envelope into its config map, so `cfg["groups"]` was always
   nil and it pushed the envelope back as the config. Now it unwraps `response.config`
   and decodes the string (an object form is tolerated too).
2. **The client map is `networkGroupMap`, not `groupMap`.** Advanced Blocking keys
   clients on IP/subnet via `networkGroupMap` (`localEndPointGroupMap` covers DoH/local
   endpoints); a config without `networkGroupMap` is rejected outright. Device mapping
   now read-modify-writes `networkGroupMap`.
3. **A group entry must carry every list key.** The app reads `name`, `allowed`,
   `blocked`, `blockListUrls`, `allowListUrls`, `allowedRegex`, `blockedRegex`,
   `regexAllowListUrls`, `regexBlockListUrls`, `adblockListUrls` with a helper that
   throws `KeyNotFoundException` when a key is missing — which fails the WHOLE config,
   not just that group. Entries are now written complete, preserving any keys already
   present so a group tuned in the Technitium console survives a rewrite.

Verified: a live round-trip on mon (the corrected shape is accepted, the old shape
reproduced the error) plus a bisection (`E1`/`E2`/`E3` rejected, `E5` accepted) that
pinned the required keys; `go build ./... && go vet ./... && go test ./...` green,
including a new suite that fakes the server's envelope and its required-key rejection;
the built binary pushed group `test` (`youtube.com` blocked) to the LIVE server, and a
throwaway live probe mapped the device into `networkGroupMap`.

### Git-synced state — being switched on for mon (PR #49, fork → `friis/mon`)

`mon.kidnsStateSync.enable = true` (one line in `hosts/mon/kidns.nix`). The state mirror
code was merged long ago but left off; the prerequisites now all exist: the
`kidns-glue-env` sops secret already carries `STATE_GIT_CREDENTIALS`, and that token has
**push** (and admin) on the private `friis/dns` (checked through the Forgejo API), whose
default branch `main` is what the module configures. The unit's `preStart` writes the
credential store and does a non-fatal first clone.

`hosts/mon/**` is not on the CI rsync track, so it lands on mon's next NixOS activation
(hourly `system.autoUpgrade`), not on merge.


### Device assignment + profile ownership (`feat/profile-owners`, unpushed)

The point of this slice: **a device is assigned to its person automatically at sign-in,
and profiles belong to people rather than to administrators.** It exists because the
already-merged "adopt on login" path never actually fired in production, for three
separate reasons - all three are now fixed, and the model was reshaped while doing it.

1. **The recorded address was the proxy's.** `clientIP` read only `r.RemoteAddr`, and
   `kidns.jaoa.dk` is served by Traefik (a podman container) proxying to the host, so
   every sign-in looked like it came from the proxy. Proven on the live store: the only
   SSO user had exactly one source address, Traefik's. Fix: `services.kidns-glue.trustedProxies`
   (env `GLUE_TRUSTED_PROXIES`) - when the peer is inside one of those CIDRs the address
   comes from `X-Forwarded-For`, right-most hop first. Never believed from an untrusted
   peer, because the port is reachable directly over the tailnet.
2. **A missing profile blocked adoption.** `adoptDevice` returned early when the person
   had no profile (`devices.profile_id` was NOT NULL). Migration 0004 makes it nullable,
   so a device can have no profile of its own.
3. **An existing device was never claimed.** Now an address that already has an unowned
   device is claimed by the person signing in from it; a device owned by someone else is
   left alone.

The model, as agreed with jaoa:

- A profile has **owners** (one or more people) via `profile_owners(profile_id, user_id,
  is_default)`. A profile's owners may **edit** it (lists, schedule, pause) - no admin
  needed. **Anyone signed in may create** a profile (they own it) and **clone any**
  profile (the clone is theirs, with its own Technitium group). Granting ownership and
  everything household-wide stays admin-only.
- A person may own several profiles and has exactly **one default** among them - the
  profile a newly adopted device starts on. A profile-less device follows its owner's
  default, then the service `defaultProfile`, then nothing (unmapped/unfiltered).
- A device has exactly one profile; its own **owner** may pick it. Device add/rename/
  IP/MAC/delete stay admin-only.
- An adopted device is named **after its address** - the key everything is matched on -
  and can be renamed from the Devices page.
- The state document expresses ownership in ONE place: `profiles[].owners`, with
  `users[].default_profile` (must be one they own). `devices[].profile` is optional.
  Version stays 1 (dev; no back-compat needed).
- `clientIP`'s precedence, the ownership gates and the fallback chain are all covered by
  tests: `internal/webui/webui_ownership_test.go` (adoption, claiming, proxy trust,
  clone, ownership grants, defaults, device-profile-by-owner) plus the updated gates in
  `webui_test.go` and the document round trip in `internal/state/state_test.go`.

Verified: `go build ./... && go vet ./... && go test ./...` green in the devshell;
`nix build .#kidns` builds; the module evaluates inert (no `GLUE_TRUSTED_PROXIES`) and
sets it when configured.

**Still needed on mon (a separate fork+PR):** set `services.kidns-glue.trustedProxies` to
the podman bridge subnet Traefik sits on, and make sure the `users` profile that
`defaultProfile` names actually EXISTS and is owned (it does not today - the live store
has only a `test` profile, so the current SSO user was provisioned with no profile).
Migration 0004 rebuilds `users` and turns each user's old single `profile_id` into an
owned default profile; it drops the runtime-only `user_source_ips` rows (they cascade
from the rebuilt table and are re-recorded at the next sign-in).


### Device identity - IP-keyed devices, discovery naming (`feat/device-identity`, unpushed)

Supersedes the login-time adoption in the slice above. Signing in is now a pure
authentication step that records nothing about the client; it neither creates nor
claims a device. The model:

- A device is keyed by its **IP** (already UNIQUE). Its **name** is a separate,
  editable label that defaults to the IP and must be unique case-insensitively.
  Migration `0005_device_identity.sql` adds the `devices(name COLLATE NOCASE)`
  unique index (de-duplicating any pre-existing case-insensitive clashes as
  `name-<id>`) and drops the now-unused `user_source_ips` table.
- Devices enter the registry only by an admin action: a manual add, or **adopt**
  from the "Seen on your network" discovery list (Phase 4), built from Technitium's
  query log.
- The discovery list is enriched with device names from a **read-only** Tailscale
  API token (`GET /api/v2/tailnet/-/devices`, `devices:read`); with no token the
  list still renders and shows plain addresses. New package: `internal/tailscale`.
- `services.kidns-glue.trustedProxies` / `GLUE_TRUSTED_PROXIES` are **removed** -
  the deleted login-adoption path was their only reader.

Verified: `go build ./... && go vet ./... && go test ./...` green in the devshell;
`nix build .#kidns` builds.

**Open steps (human):**
- Provide the Tailscale token as a root-only file and set
  `services.kidns-glue.tailscale.apiTokenFile` on the host; the module hands it to
  the service via systemd `LoadCredential` and sets `GLUE_TAILSCALE_API_TOKEN_PATH`,
  so the token stays off the argv and the process environment. A literal
  `apiToken` / `GLUE_TAILSCALE_API_TOKEN` is available for dev. `nixos/hosts/kidns/
  default.nix` carries a `NOTE(verify)` placeholder for the path - confirm it once
  the secret exists.
- Inspect the store before deploying the migration: the `CREATE UNIQUE INDEX` on
  `devices(name)` fails loudly if two existing rows still collide case-insensitively
  after de-duplication. Copy `kidns.db`, `-wal` and `-shm` together when inspecting.


### SSO is now live in production

`mon.kidnsOIDC.enable = true` and mon has activated, so `kidns.jaoa.dk` signs people in
through Keycloak (verified on the host: the `kidns-glue` unit is active and carries
`GLUE_OIDC_ISSUER` / `_CLIENT_ID` / `_REDIRECT_URL`). New SSO users default to the
`users` profile; the shared password stays as break-glass. Phase 3b is done.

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

### Human gates

1. ~~Switch SSO on and deploy~~ **DONE** - `mon.kidnsOIDC.enable = true` on `friis/mon`
   master and mon has activated; `kidns.jaoa.dk` signs people in through Keycloak.
2. ~~Decide the default profile for new SSO users~~ **DONE** - the top-level
   `services.kidns-glue.defaultProfile = "users"`; the shared password stays as
   break-glass.
3. ~~Merge PR #47 and activate mon~~ **MERGED** (`e33657a`). mon fetches mon master on
   its hourly `system.autoUpgrade`, so the new kidns binary arrives by itself; a manual
   `nixos-rebuild switch` only makes it sooner.

## Resume checklist (do these in order)

```bash
# 0. toolchain (no system go; the devshell provides it)
export PATH="$(nix develop ~/git/kidns -c sh -c 'echo $PATH'):/usr/bin:/bin"
cd ~/git/kidns/kidns && go build ./... && go vet ./... && go test -count=1 ./... && nix build .#kidns

# 1. push this document (a doc-only commit on top of the merged code)

# 2. Nothing is open on the human side. SSO is live, the editing slices are on kidns
#    master (c7d5945), and mon's kidns input bump is merged (PR #47, e33657a). mon swaps
#    in the new binary on its next hourly system.autoUpgrade - no manual step, and the CI
#    rsync is irrelevant for a flake.lock change.

# 3. jaoa: push and merge feat/device-discovery (cc40031). It sits on top of the two
#    unpushed master commits (cab5848, 9b0e578), so push master first or merge the branch
#    as a whole. After the merge, mon's next hourly autoUpgrade brings the new binary; no
#    host-side change is needed for a code-only bump.

# 4. jaoa: push and merge feat/profile-owners (device assignment + profile ownership,
#    incl. migration 0004 and the trustedProxies option). THEN the mon fork+PR that sets
#    `services.kidns-glue.trustedProxies` to the podman bridge subnet - the option only
#    exists once mon's kidns input is bumped past that merge. Without it every sign-in is
#    still attributed to Traefik and no device is assigned to anyone.
#
# 5. jaoa: push and merge feat/technitium-advanced-blocking (d3f56e7) - the fix that
#    lets the glue write to Technitium at all. Until it is merged and mon's kidns input
#    is bumped past it, no profile edit, custom domain or device mapping reaches the
#    resolver (the live instance was made correct by hand from this fix's verified
#    shape, but the running service cannot yet maintain it). Code-only: no host change.
#
# 6. jaoa: review and merge friis/mon PR #49 (enable mon.kidnsStateSync). It lands on
#    mon's next NixOS activation (hourly system.autoUpgrade); no manual step.
#    NOTE: `GLUE_TRUSTED_PROXIES` sitting in the kidns-glue-env secret does NOTHING -
#    the service reads only TECHNITIUM_API_TOKEN / NTFY_AUTH_TOKEN /
#    GLUE_SHARED_PASSWORD_HASH / OIDC_CLIENT_SECRET from that file, and reads
#    GLUE_TRUSTED_PROXIES from the ENVIRONMENT only. So step 4's host edit is still
#    required; the secret line is inert and can be removed.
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

Done:

1. ~~`OIDC_CLIENT_SECRET` in the `kidns-glue-env` sops secret~~ **DONE** (friis/mon).
2. ~~model the options + wire mon~~ **DONE**: `services.kidns-glue.oidc` is a modeled
   option group in `nixos/modules/glue.nix` - `enable`, `issuer`, `clientId`,
   `redirectUrl`, `adminGroup`, and the secret as either `clientSecret`
   (literal env `GLUE_OIDC_CLIENT_SECRET`) or `clientSecretFile` (a file, handed over via
   systemd LoadCredential, surfaced as `GLUE_OIDC_CLIENT_SECRET_PATH`; preferred, e.g. a
   sops secret). mon keeps only a thin `mon.kidnsOIDC.enable` gate and sets the values on
   `services.kidns-glue.oidc`; its kidns input is bumped to `272469a` (PR #38, merged).
3. ~~verify the env in both states~~ **DONE** (no `GLUE_OIDC_*` when disabled; exactly the
   three vars when enabled).

Left to do:

4. ~~set `mon.kidnsOIDC.enable = true;` and activate mon~~ **DONE** (mon master). The
   secret resolves from the `kidns-glue-env` credentials file.

## Phase 2b/5 — UI editing (the "much simpler than Technitium" goal)

The UI started read-only; the API already supports all of it. Remaining slices, in
this order, each independently deployable:

1. ~~**Devices**~~ **DONE** (merged, `611ddbc`): an "Add device" form and per-row
   inline editing (a profile select+Save, plus rename/IP/MAC/owner/delete behind an
   "Edit" disclosure). Admin-only, with a per-session CSRF token on every mutating
   form; a successful POST 303s back to `/devices`, a rejected one re-renders with an
   inline banner and the values you typed. Writes push to Technitium immediately
   (device mapping + `ApplyNow`); the background tick is the safety net.
2. ~~**Roles**~~ **DONE** (merged, `1accf46`): a role select + Save per row on the
   People page (`POST /users/{id}/role`), admin-only and CSRF-protected. New users
   default to `user`; only an admin can grant `admin`. This is the primary way roles
   are managed now that the Keycloak client ships without a groups mapper - the OIDC
   group path still works if a `groups` claim is present, but it only decides the role
   at first provisioning (an existing user's role is never recomputed on later logins,
   so a UI change sticks). The admin/CSRF gates now render a shared `forbidden` page
   instead of the devices page.
3. ~~**Profiles**~~ **DONE** (kidns `master` `cded9cf`, in the `c7d5945` bump): an
   "Add a profile" form plus per-profile "Edit" (name, description, unrestricted,
   ticked named blocklists/allowlists, custom allow/block domains), admin-only and
   CSRF-protected, plain POST + 303 back to `/profiles` with typed values kept on a
   rejected submission. The Technitium group is slugged from the name at creation and
   never renamed afterwards; a same-slug name gets a `-2` suffix instead of adopting
   another profile's group. Deleting a profile is refused while devices still point at
   it, and best-effort removes the group from Advanced Blocking.
4. ~~**Schedules**~~ **DONE** (kidns `master` `9416510`, in the `c7d5945` bump): a weekly editor at
   `/profiles/{id}/schedule` - one day select plus two time fields per line, blank lines
   dropped on save, so an empty grid means "blocked always". Overnight windows are now
   representable: **the store rule was relaxed** (decided with jaoa) so a start after the
   end wraps midnight, matching the API validator, the state-document validator and
   `scheduler.inScheduleWindow` (which also looks at the previous day's window in the
   small hours). `scheduleSummary` marks a wrapping window with `+1`.
5. ~~**Kill switch + temporary overrides**~~ **DONE** (kidns `master` `9416510`, in the `c7d5945` bump):
   the overview has a kill-switch form (pause all blocking for N minutes, optional
   reason, resume now) and each profile card has "pause for N minutes" / "resume now".
   Minutes are validated 1..10080 so a typo cannot pause forever.
6. ~~**Mobile polish**~~ **DONE** (kidns `master`): under 40rem every table
   collapses into stacked cards - each `td` carries a `data-label` and the CSS
   renders it as the field name; empty-state rows stay plain text. The header
   wraps its nav onto a second, horizontally scrollable row and the profile
   `<dl>` goes single-column. Verified by rendering the real templates in a
   browser at 375px and 1280px (no horizontal overflow, desktop tables
   unchanged).

Keep forms plain POST + redirect (a successful POST should redirect, so refresh
does not resubmit); htmx is only needed for inline partials.

## Phase 4 — device discovery

**DONE, sitting locally on `feat/device-discovery` (`cc40031`, unpushed).** The
Devices page has an admin-only "Seen on your network" table: clients Technitium
answered for in the last 24 hours, newest first and unknowns first. An unknown
address gets an "Adopt" disclosure that posts to the existing create-device route
(name, profile, owner), so it keeps the same validation, CSRF and immediate
Technitium push as a manual add. A dead query log leaves the page at 200 with a
note; non-admins never trigger the query. `QueryLogsNewest` asks the log API for
descending order because the API caps a page at 1000 rows with no cursor -
ascending order would fill the window with its oldest entries and hide recent
activity. Verified in the real binary at 375px and 1280px, including an adopt
submission that landed in the store.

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
- **A profile's Technitium group is chosen once, at creation** (slug of the name, with a
  `-2`/`-3` suffix on collision) and never changes: renaming a profile leaves the
  Advanced Blocking group - and every device mapped to it - alone. To truly rename a
  group, delete the profile and recreate it.
- **A schedule window whose start is after its end wraps midnight** (21:00-06:00 is an
  allow window running into the next morning, and it belongs to its start day). Three
  places must agree: the API's `validWindow`, the state schema's `validAllow` (both
  reject only equal ends) and `scheduler.inScheduleWindow`, which also matches the
  *previous* day's wrapping window during the small hours - and any new validator must be
  kept in step with those three.
- **To eyeball the UI, run the real binary** with dummy config:
  `GLUE_LISTEN_ADDRESS=localhost GLUE_PORT=8099 GLUE_SHARED_PASSWORD_HASH=<sha256 hex of
  a throwaway password> TECHNITIUM_API_TOKEN=<dummy> GLUE_NTFY_URL=<dummy>
  GLUE_NTFY_TOPIC=<dummy> ./kidns serve`. All of those are required before it will start
  (ntfy url AND topic together, or neither). Seed the SQLite DB directly for content -
  but timestamp rows with the store's own layout `2006-01-02T15:04:05.000000000Z`, or
  `parseTime` fails and every page renders "Not found".
- **Never paste a masked token back into a command.** Tool output masks addresses as
  `[IP_ADDRESS]`; copying that text into a flag makes it a literal (DNS lookup of
  `IP_ADDRESS` fails). Use a hostname (`localhost`) instead of an address literal.
- **The scheduler tick default is 1m** (was 30s), in `config.go`, `nixos/modules/glue.nix`
  and the README. Edits apply immediately; the tick only catches time-driven transitions
  (window boundaries, override/kill-switch expiry), so a boundary can flip up to a minute
  late - deliberately accepted.
- **Technitium's Advanced Blocking config shape** (verified against app 11.2.1 / server
  15.5.1 on mon): `GET /api/apps/config/get` wraps the config as
  `{"status":"ok","response":{"config":"<config as a JSON STRING>"}}` - it must be
  unwrapped AND decoded twice. The client→group map is `networkGroupMap` (IP/subnet →
  group); `localEndPointGroupMap` covers DoH/local endpoints; there is **no `groupMap`**.
  A group entry must carry every list key (`allowed`, `blocked`, `blockListUrls`,
  `allowListUrls`, `allowedRegex`, `blockedRegex`, `regexAllowListUrls`,
  `regexBlockListUrls`, `adblockListUrls`) plus `name` - the app's `ReadArray` throws
  `KeyNotFoundException`, which the API reports as
  `"The given key was not present in the dictionary"` and which rejects the WHOLE config,
  not just that group. `blockAsNxDomain`/`allowTxtBlockingReport`/`blockingAddresses` have
  defaults but are written anyway. Both auth forms work (`?token=` query param and
  `Authorization: Bearer`). Source to read for the exact model:
  `github.com/TechnitiumSoftware/DnsServer` → `Apps/AdvancedBlockingApp/App.cs`
  (the `Group` class + `InitializeAsync`).
- **Reading the live kidns SQLite store: copy the `-wal` file too.** The service runs
  SQLite in WAL mode, so `cat kidns.db` alone misses every row committed since the last
  checkpoint - a device that plainly exists (the log shows it being saved) looks absent.
  Copy `kidns.db`, `kidns.db-wal` and `kidns.db-shm` and open the `.db` locally.
- **`GLUE_TRUSTED_PROXIES` in a credentials file is INERT.** The service reads only
  `TECHNITIUM_API_TOKEN`, `NTFY_AUTH_TOKEN`, `GLUE_SHARED_PASSWORD_HASH` and
  `OIDC_CLIENT_SECRET` from the dotenv; every other knob (`GLUE_TRUSTED_PROXIES`,
  `GLUE_GIT_STATE_*`, `GLUE_OIDC_*`) comes from the ENVIRONMENT. A `GLUE_TRUSTED_PROXIES`
  line in `kidns-glue-env` does nothing on its own - the host must set the module option
  (which renders the env).

## Conventions

- kidns is jaoa's repo on GitHub: develop locally, commit on a feature branch,
  jaoa pushes. Never push.
- friis/mon is jaoa's code repo: changes go via a **fork + PR** from
  `hermes-walnut`, never a direct push, and never deploy before the merge.
- `friis/dns` is the git-mirrored state repo; keep it **private** (device names,
  MACs and addresses live in it).
- **Clean up throwaway git worktrees when done** - `git worktree remove --force <dir>`
  then `git worktree prune` (and delete the merged branch). Never leave one behind.
