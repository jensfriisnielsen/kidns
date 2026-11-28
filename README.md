# kidns

Self-hosted, FOSS DNS-based parental controls: [Technitium DNS Server](https://technitium.com/dns/)
as the resolver, plus a small Go "glue" service that adds what Technitium doesn't have
natively - a device/profile model, weekly schedules, temporary overrides, a kill switch,
and real-time alerting via [ntfy](https://ntfy.sh/) - all deployed as a NixOS flake.

**Status: build-verified, not yet hardware-verified.** `go build ./... ` / `go vet ./...`
pass, the binary was smoke-tested end-to-end (login, profile/device CRUD, kill switch,
graceful handling of an unreachable Technitium), `nix flake show`/`nix build .#kidns`
succeed with a real `vendorHash`, and the full `kidns` NixOS system config evaluates
cleanly given a real `fileSystems`/bootloader config. What's *not* verified: the actual
`nixosTest` VM run (`nix flake check`, which boots Technitium + glue together in a VM -
left running in the background, may still be in progress), and anything that needs real
hardware (the Pi itself, OpenWrt, a live Technitium instance's exact API response shapes).
See "First things to do on a real machine" below for what's left.

## How it works

- **Technitium DNS Server** runs via nixpkgs's own native `services.technitium-dns-server`
  module (no container). It does DNS resolution and per-client policy via its bundled
  "Advanced Blocking" app, which maps client IP -> named group, each with its own
  blocklists/allowlists.
- **The glue service** (`kidns/`, a single Go binary called `kidns`) adds:
  - A **device/profile model**: a profile (ruleset) is assigned to a device (by IP); you
    switch a device's active profile with one API call.
  - **Weekly recurring schedules** and **temporary overrides** (pause / allow-until),
    since Technitium has no built-in scheduler - the glue service re-evaluates every
    ~1m (and immediately after an edit) and pushes `enableBlocking` changes to
    Technitium's Advanced Blocking config.
  - A **kill switch** (pause everything).
  - **Real-time alerts to ntfy** when a restricted device queries a blocked domain,
    deduplicated so you don't get the same alert twice (Technitium has no webhooks, so
    this polls its query log every ~15s).
  - A **REST API** and an embedded web UI (`internal/webui`, phase 2) - server-rendered
    HTML with templates + a vendored htmx, so the tailnet-only host needs no outbound
    access. Pages: overview (kill switch + per-profile state), profiles, schedules,
    devices, people and activity; sign-in reuses the shared password (or SSO) and the
    same session cookie as the API. **Everything is editable through the UI** - profiles
    (create, clone, edit and delete, blocklists/allowlists, custom domains, weekly schedule
    with overnight windows), devices (add, rename, change profile, set owner, delete),
    roles, the kill switch and per-profile pauses - with a per-session CSRF token and an
    immediate push to Technitium. Editing a profile needs to be one of its owners (admins
    can edit anything); the REST API remains complete for everything.

Policy is **DNS-only, best-effort** by design (no firewall-level anti-circumvention) and
the OpenWrt router's DHCP configuration is **never touched automatically** - you manage
device IP reservations yourself in OpenWrt's own UI; the glue service only manages the
Technitium side of the IP-to-profile mapping.

## Git-synced state

The glue service keeps its runtime truth in SQLite, but mirrors the *policy* state
(profiles, devices, named block/allow lists, schedules, the kill switch) into a single
YAML document in a git repository, so every change is versioned, reviewable and
recoverable. Runtime-only data (temporary overrides, alert history, log cursors, tracked
source IPs) is deliberately excluded - it would only add churn.

The document ("schema version 1") looks like this:

```yaml
version: 1
settings:
  kill_switch: { active: false }
blocklists:                       # named definitions, referenced by name below
  ads: https://example.test/hosts
  social: [ https://example.test/social-hosts, x.com ]   # one URL, or a list
allowlists:
  school: [ classroom.google.com ]
profiles:
  - name: kids
    technitium_group: kids
    owners: [lea, sam]            # who this profile belongs to (they may edit it)
    blocklists: [ads, social]
    allowlists: [school]
    custom_allowed: [minecraft.net]
    schedules:                    # allow-windows: blocking is OFF inside them
      - { days: [mon, tue, wed, thu, fri], allow: "06:00-21:00" }
      - { days: [sat, sun],              allow: "07:00-22:00" }
      # a window may also wrap past midnight: "21:00-06:00" covers the evening and
      # the next morning
devices:
  - { name: "Lea iPad", mac: "aa:bb:cc:dd:ee:ff", ip: "[IP_ADDRESS]", profile: kids, owner: lea }
  - { name: "Spare tablet", ip: "[IP_ADDRESS]" }   # no profile: follows its owner's default
users:
  - { username: lea, role: user, default_profile: kids }  # must be one of her profiles
  - { username: parent, role: admin }
```

A list definition is either a single URL or a list; entries may each be an upstream list
URL or a literal domain. Allowlists take precedence over blocklists.

**Ownership** is expressed in exactly one place: a profile lists its `owners`, and a
person carries only their `default_profile` (which must be one of the profiles they own).
That default is what a device starts on when the person signs in from it.

### CLI

```
kidns export --db <path> [--out <file|->]                 # render the state document
kidns import --db <path> --in <file|->                    # rebuild a fresh DB from a document
kidns sync   --db <path> --git-dir <tree> [--no-commit]   # one-shot render + commit + push
```

### Continuous mirror

Set `services.kidns-glue.gitState.enable = true` (see `nixos/modules/glue.nix`) and the
service renders the document every `interval` and commits+pushes it only when it changed
(the working tree must already be a clone with the remote configured, and the service
needs credentials for it - hand in a deploy key via
`gitState.extraEnvironment = { GIT_SSH_COMMAND = "ssh -i ..."; }`). kidns itself never
stores a git secret.

`users` is real: people and device owners round-trip through the document. Passwords and
OIDC subjects are deliberately internal and never written to git.

## People and sign-in

The service knows *people*, not just devices.

- **Local passwords** (works today, no IdP needed): `kidns passwd --username lea
  --password-stdin --role user --profile kids` creates a person or sets their password.
- **Single sign-on**: point it at an OIDC provider and the login page offers it.
  Via the NixOS module:
  ```
  services.kidns-glue.oidc = {
    enable           = true;
    issuer           = "https://auth.example/realms/jaoa";
    clientId         = "kidns";
    redirectUrl      = "https://kidns.example/auth/callback";
    # adminGroup     = "kidns-admin";  # members become admins; unset = nobody is
    # clientSecret   = "...";          # literal (readable from the unit env)
    clientSecretFile = "/run/secrets/kidns-oidc-client-secret";  # preferred: a file, e.g. a sops secret
  };

  # Defaults the SERVICE applies when it provisions a NEW user (a person's first
  # OIDC login); an OIDC admin group still wins over `defaultRole`. These are
  # backend defaults - the `kidns passwd` CLI only sets what you pass explicitly.
  defaultRole    = "user";   # "admin" or "user"
  defaultProfile = "kids";   # exact profile name; "" = none
  ```
  Running the binary directly, the OIDC knobs are the env vars `GLUE_OIDC_ISSUER`,
  `GLUE_OIDC_CLIENT_ID`, `GLUE_OIDC_REDIRECT_URL`, `GLUE_OIDC_ADMIN_GROUP`, plus the
  secret as either `GLUE_OIDC_CLIENT_SECRET` (literal) or `GLUE_OIDC_CLIENT_SECRET_PATH`
  (a file holding only the secret; wins over the literal). The new-user defaults are the
  top-level `GLUE_DEFAULT_ROLE` / `GLUE_DEFAULT_PROFILE` (the older
  `GLUE_OIDC_DEFAULT_PROFILE` is still read as a fallback); the legacy `OIDC_CLIENT_SECRET`
  in the credentials file still works. The IdP client needs the redirect URI above; if you
  want IdP-driven admins it must also put **groups** in the ID token (Keycloak: a Group
  Membership mapper). People are provisioned on first login; a name already linked to a
  *different* subject is refused rather than rebound.
- **Roles**: `admin` or `user`; the shared household password is a **break-glass admin**,
  so an IdP outage cannot lock you out of your own DNS. Admins can set anyone's role from
  the People page (`/users`); new people start at `defaultRole` (default `user`).
- **Profiles have owners.** A profile belongs to one or more people, and its owners may
  edit it (change its lists, schedule, pause it) whether or not they are admins. Anyone
  signed in may **create** a profile - they own it - and **clone** any profile in the
  system, which gives them a private copy (a new Technitium group, so the two never
  interfere). Assigning ownership and everything household-wide (the kill switch, roles,
  adding/deleting devices) stays admin-only.
- **Devices are added by hand or adopted from discovery** - signing in does NOT
  record anything about the client, and creates or claims no device. A device is
  keyed by its **IP address** (unique); its **name** is a separate, human-facing
  label that defaults to the IP, is editable from the Devices page, and must be
  unique (case-insensitively). Admins add a device manually, or **adopt** one from
  the **"Seen on your network"** list, which is built from Technitium's **query
  log**: clients Technitium answered for in the last 24 hours, on our own networks
  only (loopback/RFC1918/link-local/ULA/CGNAT - a phone on mobile data is ignored).
  The adopt form pre-fills the name from your tailnet when a read-only Tailscale
  token is configured (below); otherwise it shows the address.

  A device's own owner may point it at a profile; everything else about a device
  stays admin-only. A device with no profile of its own follows its owner's
  default profile, then the service-wide `defaultProfile`, and is unfiltered
  (unmapped in Technitium) if neither exists.
- **Optional Tailscale naming.** Give the discovery list real hostnames by
  pointing it at a **read-only** Tailscale API token (`devices:read`). Via the
  module:
  ```
  services.kidns-glue.tailscale = {
    # tailnet = "-";  # "-" = the token's own tailnet
    apiTokenFile = "/run/secrets/kidns-tailscale-token";  # preferred: a file (e.g. a sops secret)
    # apiToken   = "...";  # literal (readable from the unit env)
  };
  ```
  Running the binary directly, the knobs are `GLUE_TAILSCALE_API_TOKEN` (literal)
  or `GLUE_TAILSCALE_API_TOKEN_PATH` (a file holding only the token; wins over the
  literal, so the token can stay off the process environment), plus
  `GLUE_TAILSCALE_TAILNET`. With no token the list still works and simply shows
  addresses.

## Repo layout

```
flake.nix                      # nix flake: packages.kidns, nixosModules.*, nixosConfigurations.kidns
nixos/
  modules/technitium.nix       # thin wrapper enabling services.technitium-dns-server
  modules/glue.nix             # services.kidns-glue.* options + systemd unit
  modules/profile.nix          # services.kidns.enable - wires both together
  hosts/kidns/                 # the actual host config (fill in the placeholders)
  tests/integration.nix        # NixOS VM test (nix flake check)
pkgs/kidns.nix                 # buildGoModule derivation for the kidns binary
kidns/                         # the Go glue service (module github.com/jensfriisnielsen/kidns)
  cmd/kidns/main.go
  internal/{config,store,technitium,scheduler,alerter,api,state}/
```

## First things to do on a real machine

Steps 1-3 and 6 below are already done and committed (verified via an actual `nix`/`go`
toolchain). What's left:

1. ~~`cd kidns && go mod tidy`~~ - done; `go.sum` is committed.
2. ~~`go build ./...` / `go vet ./...` inside `kidns/`~~ - both pass.
3. ~~`nix build .#kidns`~~ - builds a static binary; `vendorHash` in `pkgs/kidns.nix` is the
   real one.
4. `nix flake check` - runs the VM integration test in `nixos/tests/integration.nix`.
   Several steps in that test are marked `TODO(verify)` because they depend on
   Technitium's exact first-run bootstrap and API response shapes, which weren't
   confirmed against a live instance - check its actual result and fix those up as they
   surface. (An earlier bug where the test didn't pick up `pkgs.kidns-glue` - the
   overlay providing it was only wired into `nixosConfigurations.kidns`, not
   `checks.integration` - has been fixed in `flake.nix`.)
5. On the actual Raspberry Pi: install NixOS, then run `nixos-generate-config` and
   replace the placeholder `nixos/hosts/kidns/hardware-configuration.nix` with the real
   output. Fill in `nixos/hosts/kidns/default.nix`'s `ntfyUrl`/`ntfyTopic` and anything
   else marked `NOTE(verify)` (hostname, networking, stateVersion, etc. - whatever your
   base NixOS-on-ARM image needs that wasn't part of this project's settled scope).
6. ~~`nix flake lock`~~ - done; `flake.lock` is committed (pinned to a `nixos-unstable`
   rev as of 2026-11-21 - re-run `nix flake update` whenever you want newer packages).

## Secrets

Create, by hand, on the target machine (root-owned, mode 0400, **never committed**):

```
# /etc/kidns-glue/secrets.env
TECHNITIUM_API_TOKEN=<mint this in Technitium's web console after its first-run setup>
NTFY_AUTH_TOKEN=<optional - omit if your ntfy topic needs no auth>
GLUE_SHARED_PASSWORD_HASH=<hex sha256 of your shared household password>
```

Compute the password hash with e.g. `printf '%s' 'your-password' | sha256sum | cut -d' ' -f1`.

This file is loaded via systemd `LoadCredential`, so it's readable by the glue service's
`DynamicUser` without being world-readable on disk. The path is configurable via
`services.kidns-glue.secretsFile` (default shown above).

## Deploying

```
nixos-rebuild switch --flake .#kidns --target-host <tailscale-ip-or-hostname> --use-remote-sudo
```

## One-time manual setup (outside this repo, by design)

- **OpenWrt DHCP reservations**: for each device you want policy to apply to, give it a
  static IP reservation in OpenWrt's own UI, keyed by MAC. The glue service's device
  model binds to that stable IP - it does not configure OpenWrt.
- **Point your network's DNS at the Pi** (in OpenWrt, or per-device) - how you do this is
  up to your existing setup.
- **Tailscale**: assumed already running on the Pi (or reachable via your existing
  tailnet) - not set up by this repo.
- **Technitium first-run**: after first boot, open `http://<pi>:5380`, complete the setup
  wizard, then mint an API token for the glue service (Technitium's UI has a "Create API
  Token" option) and put it in the secrets file above.
- **Install the "Advanced Blocking" app** (Apps > App Store > "Advanced Blocking" >
  Install): **confirmed empirically this is NOT bundled by default** - a fresh Technitium
  instance's `/api/apps/list` is empty, and the whole per-device/per-profile policy model
  in this project depends on this app (it's what maps client IP -> named group with its
  own blocklists/schedule). Also install the **"Query Logs (Sqlite)"** app from the same
  store - the alerter needs it, and the glue service's default
  `technitiumLogAppName`/`technitiumLogAppClassPath` options assume you installed exactly
  this one (CONFIRMED via APIDOCS.md: `/api/logs/query` requires both as mandatory
  parameters identifying which installed app's log data to read - set those two options
  explicitly if you install a different query-log app, e.g. the MySQL/PostgreSQL/SQL
  Server variants). Both app installs require the Pi to have normal outbound internet
  access, since Technitium resolves app-store hostnames itself rather than via the host's
  resolver.
- **Blocklist catalog**: seed `POST /api/v1/blocklists` with a few starter entries once
  the glue API is up, e.g.:
  - Ads/trackers: Steven Black's Unified Hosts -
    `https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts` (kind: `hosts`)
  - Adult content: Steven Black's porn variant -
    `https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/porn/hosts`
  - Social media: Steven Black's social variant -
    `https://raw.githubusercontent.com/StevenBlack/hosts/master/alternates/social/hosts`
  - **Video/streaming and gaming have no good wholesale public blocklist** (curated lists
    block ads *within* these services, not the services themselves) - handle these via a
    profile's `custom_blocked_domains` instead, e.g. `youtube.com`, `googlevideo.com`,
    `netflix.com`, `twitch.tv`, `steampowered.com` (verify current hostnames before
    relying on them).
  - Verify all of the above URLs still resolve/are current before relying on them.

## Known gaps / punch list

Verified so far (on a machine with `nix`/`go` available): `go build ./...` and
`go vet ./...` pass; the binary was smoke-tested live (login, profile/device CRUD, kill
switch, graceful errors when Technitium is unreachable); `nix build .#kidns` succeeds with
a real `vendorHash`; `flake.lock` is committed; the full `kidns` NixOS config evaluates
cleanly given a real `fileSystems`/bootloader config.

**The `nixos/tests/integration.nix` VM test passes** (`nix build .#checks.x86_64-linux.integration`), including live-verified behavior: Technitium's default admin/admin first-run login, the glue service's full profile/device/schedule/kill-switch REST API against a real Technitium instance, and the documented degrade-gracefully 502 behavior when a device-sync can't reach a needed app. The query-log API's exact shape (`internal/technitium/logs.go`: required `name`/`classPath` params, `responseType` for blocking status) is now confirmed against APIDOCS.md and fixed accordingly.

Still open:

- `nixos/hosts/kidns/hardware-configuration.nix` is a non-functional placeholder -
  replace it entirely (step 5 above). Until you do, `nix flake check` will correctly fail
  on `nixosConfigurations.kidns` with "fileSystems does not specify your root file
  system" / no bootloader configured - that's expected, not a bug in this repo.
- The "Advanced Blocking" app's exact config JSON shape (`groupMap` field names, etc. in
  `internal/technitium/advancedblocking.go`) is still not verified against a live
  installed instance of that specific app - installing it requires outbound internet
  access that was blocked in every environment this was developed in (see the "Technitium
  first-run" note above); the read-modify-write plumbing around it *is* verified (it
  correctly surfaces "DNS application was not found" until installed, and the service
  degrades gracefully rather than crashing). Install the app on your real Pi and re-run
  the VM test, or just exercise `POST /api/v1/devices` by hand, to confirm the final piece.
- The web UI's remaining gaps are the small ones: the tables are not yet
  mobile-optimised. Editing is otherwise complete (profiles, schedules, devices,
  roles, kill switch, pauses), and devices can be **adopted from the discovery
  list** - clients seen in Technitium's query log, with unknown addresses
  highlighted and named from your tailnet when a Tailscale token is set.
- Password hashing for the shared login is a plain SHA-256 compare (stdlib-only, no
  external dependency to vendor-verify here) - fine behind Tailscale/LAN for a household
  tool, but swap in `golang.org/x/crypto/bcrypt` if you want slower, salted hashing.
