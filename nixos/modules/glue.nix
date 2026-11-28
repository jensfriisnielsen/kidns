{ config, lib, pkgs, ... }:
with lib;
let
  cfg = config.services.kidns-glue;

  # systemd materialises LoadCredential files here for a system unit. The OIDC
  # client-secret file (if configured) is handed over this way, so it can stay
  # root-only on disk while the DynamicUser still reads it.
  credentialsDir = "/run/credentials/kidns-glue.service";

  # Profile for new users: the top-level option wins; the deprecated
  # `oidc.defaultProfile` alias is honoured for back-compat when it is unset.
  effectiveDefaultProfile =
    if cfg.defaultProfile != "" then cfg.defaultProfile else cfg.oidc.defaultProfile;
in
{
  options.services.kidns-glue = {
    enable = mkEnableOption "the kidns glue service (scheduler, alerter, REST API + mobile UI)";

    package = mkOption {
      type = types.package;
      default = pkgs.kidns or (throw ''
        services.kidns-glue.package was not set, and pkgs.kidns is not available (no
        overlay providing it). Either:
          - consume this flake's nixosModules.kidns via nixosConfigurations.kidns (which
            already wires an overlay providing pkgs.kidns), or
          - set this option explicitly, e.g.
            services.kidns-glue.package = myFlakeInputs.self.packages.${pkgs.system}.kidns;
      '');
      defaultText = literalExpression "pkgs.kidns";
      description = "The kidns package (built from ../../pkgs/kidns.nix) to run.";
    };

    listenAddress = mkOption {
      type = types.str;
      default = "0.0.0.0";
      description = ''
        Address the glue REST API / mobile UI listens on. Default binds all interfaces so
        phones on the home LAN can reach it directly; Tailscale reaches it the same way
        since it's just another route to this address.
      '';
    };

    port = mkOption {
      type = types.port;
      default = 8080;
    };

    openFirewall = mkOption {
      type = types.bool;
      default = false;
      description = "Whether to open `port` in the firewall. Usually unnecessary if only reached via Tailscale/LAN that's already trusted; enable if you want it reachable from elsewhere on the LAN without further ACLs.";
    };

    stateDirectory = mkOption {
      type = types.str;
      default = "kidns-glue";
      description = "Name under /var/lib used for StateDirectory (holds the SQLite database at $STATE_DIRECTORY/kidns.db).";
    };

    technitiumApiUrl = mkOption {
      type = types.str;
      default = "http://127.0.0.1:5380";
      description = "Base URL of the local Technitium DNS Server REST API.";
    };

    technitiumLogAppName = mkOption {
      type = types.str;
      default = "Query Logs (Sqlite)";
      description = ''
        Display name of the Technitium query-log app you installed (see README's
        "Technitium first-run" section) - CONFIRMED required by `/api/logs/query`, not
        optional. Must match exactly what Technitium shows for the installed app.
      '';
    };

    technitiumLogAppClassPath = mkOption {
      type = types.str;
      default = "QueryLogsSqlite.App";
      description = "Class path of the installed query-log app, also required by `/api/logs/query`. The default matches the \"Query Logs (Sqlite)\" app's `QueryLogsSqlite.App` class.";
    };

    ntfyUrl = mkOption {
      type = types.str;
      description = "Base URL of your existing ntfy instance to push alerts to.";
      example = "https://ntfy.example.ts.net";
    };

    ntfyTopic = mkOption {
      type = types.str;
      description = "ntfy topic to publish alerts to.";
    };

    secretsFile = mkOption {
      type = types.path;
      default = "/etc/kidns-glue/secrets.env";
      description = ''
        Path to a root-owned, mode 0400 dotenv-style file (created out-of-band, NEVER
        committed to git) containing:
          TECHNITIUM_API_TOKEN=...
          NTFY_AUTH_TOKEN=...            # optional, omit if your ntfy topic needs no auth
          GLUE_SHARED_PASSWORD_HASH=...  # hex sha256 of the shared household password
        Loaded via systemd LoadCredential, so it's readable by the service's DynamicUser
        without being world-readable on disk.
      '';
    };

    scheduleTickInterval = mkOption {
      type = types.str;
      default = "1m";
      description = "Go duration string: how often the scheduler re-evaluates weekly windows/overrides/kill switch against Technitium. Edits trigger an immediate apply; this is the background safety net, so it can be a minute rather than seconds.";
    };

    logPollInterval = mkOption {
      type = types.str;
      default = "15s";
      description = "Go duration string: how often the alerter polls Technitium's query log for ntfy alerting.";
    };

    defaultRole = mkOption {
      type = types.enum [ "admin" "user" ];
      default = "user";
      description = ''
        Role the SERVICE gives a NEW user it provisions (a person's first OIDC
        login) when nothing else sets one. An OIDC admin group (see
        `oidc.adminGroup`) still takes precedence: a member always becomes
        `admin`. The `kidns passwd` CLI does NOT use this - it sets only what you
        pass explicitly and otherwise leaves the store's own default in place.
      '';
    };

    defaultProfile = mkOption {
      type = types.str;
      default = "";
      description = ''
        Profile the SERVICE gives a NEW user it provisions (a person's first OIDC
        login), and the fallback for a device that has no profile of its own.
        Empty (the default) means no profile. Matched by EXACT profile name; if no
        such profile exists the user is provisioned with no profile and the
        service logs a warning. The `kidns passwd` CLI does NOT use this.
      '';
    };

    gitState = {
      enable = mkEnableOption "mirroring the policy state to a git repository (see README's \"Git-synced state\")";

      directory = mkOption {
        type = types.path;
        default = "/var/lib/kidns-glue/state";
        description = ''
          Working tree to mirror the state into. Lives inside StateDirectory by
          default so systemd makes it writable by the service's DynamicUser. It must
          already be a git clone with the desired remote configured, and the service
          needs git credentials for that remote (e.g. a deploy key handed in through
          `gitState.extraEnvironment = { GIT_SSH_COMMAND = "ssh -i ..."; }`).
        '';
      };

      file = mkOption { type = types.str; default = "state.yaml"; description = "State file path, relative to `directory`."; };
      remote = mkOption { type = types.str; default = "origin"; description = "Git remote to push the state to."; };
      branch = mkOption { type = types.str; default = "main"; description = "Branch to push the state to."; };
      authorName = mkOption { type = types.str; default = "kidns"; description = "Commit author name for state commits."; };
      authorEmail = mkOption { type = types.str; default = "kidns@localhost"; description = "Commit author email for state commits."; };
      interval = mkOption { type = types.str; default = "10s"; description = "Go duration string: how often the state is checked for changes."; };

      extraEnvironment = mkOption {
        type = types.attrsOf types.str;
        default = { };
        description = "Extra environment for the state sync (e.g. GIT_SSH_COMMAND pointing at a deploy key).";
      };
    };

    extraEnvironment = mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = "Extra environment variables passed to the glue service - escape hatch for options not yet modeled here.";
    };

    oidc = {
      enable = mkEnableOption "OpenID Connect single sign-on for the web UI";

      issuer = mkOption {
        type = types.str;
        default = "";
        description = "OIDC issuer URL (no trailing slash). Required when `enable` is true.";
        example = "https://auth.example.com/realms/household";
      };

      clientId = mkOption {
        type = types.str;
        default = "";
        description = "OIDC client id. Required when `enable` is true.";
      };

      redirectUrl = mkOption {
        type = types.str;
        default = "";
        description = "Redirect URI registered on the client. Required when `enable` is true.";
        example = "https://kidns.example.com/auth/callback";
      };

      adminGroup = mkOption {
        type = types.str;
        default = "";
        description = ''
          IdP group whose members become admins. Empty (the default) means nobody
          is an admin via OIDC; roles are then set in the web UI. Only meaningful
          if the client emits a `groups` claim.
        '';
      };

      defaultProfile = mkOption {
        type = types.str;
        default = "";
        description = "Deprecated: use the top-level `services.kidns-glue.defaultProfile` instead. Kept as an alias.";
      };

      clientSecret = mkOption {
        type = types.str;
        default = "";
        description = ''
          The client secret, passed literally in the unit environment as
          `GLUE_OIDC_CLIENT_SECRET`. Prefer `clientSecretFile`: a literal here is
          readable by anything that can read the unit's environment.
        '';
      };

      clientSecretFile = mkOption {
        type = types.nullOr types.path;
        default = null;
        description = ''
          Path to a file holding ONLY the client secret (trailing whitespace is
          trimmed). The module hands it to the service via systemd LoadCredential
          and sets `GLUE_OIDC_CLIENT_SECRET_PATH` to that credential, so the file
          can stay root-only (e.g. a sops secret) without the DynamicUser needing
          direct read access. Takes precedence over `clientSecret`.
        '';
        example = "/run/secrets/kidns-oidc-client-secret";
      };
    };

    tailscale = {
      tailnet = mkOption {
        type = types.str;
        default = "-";
        description = ''
          Tailnet to list devices from. The default `-` means the token's own
          tailnet, which is what you want for a single-tailnet household.
        '';
      };

      apiToken = mkOption {
        type = types.str;
        default = "";
        description = ''
          Read-only Tailscale API token (`devices:read`) passed literally in the
          unit environment as `GLUE_TAILSCALE_API_TOKEN`, used to put human names
          on devices seen in Technitium's query log. Empty (the default) disables
          the enrichment and the discovery list shows plain addresses. Prefer
          `apiTokenFile`: a literal here is readable by anything that can read the
          unit's environment.
        '';
      };

      apiTokenFile = mkOption {
        type = types.nullOr types.path;
        default = null;
        description = ''
          Path to a file holding ONLY the Tailscale API token (trailing
          whitespace is trimmed). The module hands it to the service via systemd
          LoadCredential and sets `GLUE_TAILSCALE_API_TOKEN_PATH` to that
          credential, so the file can stay root-only (e.g. a sops secret) without
          the DynamicUser needing direct read access. Takes precedence over
          `apiToken`.
        '';
        example = "/run/secrets/kidns-tailscale-token";
      };
    };
  };

  config = mkIf cfg.enable {
    assertions = [
      {
        assertion = !cfg.oidc.enable || (cfg.oidc.issuer != "" && cfg.oidc.clientId != "" && cfg.oidc.redirectUrl != "");
        message = "services.kidns-glue.oidc: issuer, clientId and redirectUrl are all required when OIDC is enabled.";
      }
    ];

    systemd.services.kidns-glue = {
      description = "kidns glue service (scheduler, alerter, REST API + mobile UI)";
      wantedBy = [ "multi-user.target" ];
      wants = [ "technitium-dns-server.service" "network-online.target" ];
      after = [ "technitium-dns-server.service" "network-online.target" ];

      # The state syncer shells out to git; a systemd unit does not inherit the
      # login PATH, so name it explicitly.
      path = [ pkgs.git ];

      environment = {
        GLUE_LISTEN_ADDRESS = cfg.listenAddress;
        GLUE_PORT = toString cfg.port;
        GLUE_TECHNITIUM_API_URL = cfg.technitiumApiUrl;
        GLUE_TECHNITIUM_LOG_APP_NAME = cfg.technitiumLogAppName;
        GLUE_TECHNITIUM_LOG_APP_CLASSPATH = cfg.technitiumLogAppClassPath;
        GLUE_NTFY_URL = cfg.ntfyUrl;
        GLUE_NTFY_TOPIC = cfg.ntfyTopic;
        GLUE_SCHEDULE_TICK_INTERVAL = cfg.scheduleTickInterval;
        GLUE_LOG_POLL_INTERVAL = cfg.logPollInterval;
        GLUE_DEFAULT_ROLE = cfg.defaultRole;
      } // cfg.extraEnvironment
        // optionalAttrs (effectiveDefaultProfile != "") { GLUE_DEFAULT_PROFILE = effectiveDefaultProfile; }
        // optionalAttrs cfg.gitState.enable {
          GLUE_GIT_STATE_DIR = cfg.gitState.directory;
          GLUE_GIT_STATE_FILE = cfg.gitState.file;
          GLUE_GIT_STATE_REMOTE = cfg.gitState.remote;
          GLUE_GIT_STATE_BRANCH = cfg.gitState.branch;
          GLUE_GIT_STATE_AUTHOR_NAME = cfg.gitState.authorName;
          GLUE_GIT_STATE_AUTHOR_EMAIL = cfg.gitState.authorEmail;
          GLUE_GIT_STATE_INTERVAL = cfg.gitState.interval;
        } // optionalAttrs cfg.gitState.enable cfg.gitState.extraEnvironment
        // optionalAttrs cfg.oidc.enable (
          {
            GLUE_OIDC_ISSUER = cfg.oidc.issuer;
            GLUE_OIDC_CLIENT_ID = cfg.oidc.clientId;
            GLUE_OIDC_REDIRECT_URL = cfg.oidc.redirectUrl;
          }
          // optionalAttrs (cfg.oidc.adminGroup != "") { GLUE_OIDC_ADMIN_GROUP = cfg.oidc.adminGroup; }
          // optionalAttrs (cfg.oidc.clientSecret != "") { GLUE_OIDC_CLIENT_SECRET = cfg.oidc.clientSecret; }
          // optionalAttrs (cfg.oidc.clientSecretFile != null) { GLUE_OIDC_CLIENT_SECRET_PATH = "${credentialsDir}/oidc-client-secret"; }
        )
        // { GLUE_TAILSCALE_TAILNET = cfg.tailscale.tailnet; }
        // optionalAttrs (cfg.tailscale.apiToken != "") { GLUE_TAILSCALE_API_TOKEN = cfg.tailscale.apiToken; }
        // optionalAttrs (cfg.tailscale.apiTokenFile != null) { GLUE_TAILSCALE_API_TOKEN_PATH = "${credentialsDir}/tailscale-api-token"; };

      serviceConfig = {
        # systemd only expands a bare $VAR when it's the whole argument; concatenated with
        # literal text like this it needs explicit ${VAR} braces (escaped here so Nix
        # passes the literal "${...}" through to systemd instead of trying to interpolate
        # it itself) - a real bug caught by the nixosTest VM run.
        ExecStart = "${cfg.package}/bin/kidns serve --db \${STATE_DIRECTORY}/kidns.db --credentials-file \${CREDENTIALS_DIRECTORY}/secrets";
        DynamicUser = true;
        StateDirectory = cfg.stateDirectory;
        LoadCredential = [ "secrets:${cfg.secretsFile}" ]
          ++ optional (cfg.oidc.enable && cfg.oidc.clientSecretFile != null)
               "oidc-client-secret:${toString cfg.oidc.clientSecretFile}"
          ++ optional (cfg.tailscale.apiTokenFile != null)
               "tailscale-api-token:${toString cfg.tailscale.apiTokenFile}";
        Restart = "always";
        RestartSec = "5s";

        # When the state mirror is on, the working tree lives under StateDirectory
        # (already writable by the DynamicUser) - allow writes to it explicitly.
        #
        # The leading "-" is load-bearing. systemd FAILS THE WHOLE START
        # (status=226/NAMESPACE) when a ReadWritePaths= entry does not exist, and
        # it does that during mount-namespace setup - i.e. BEFORE ExecStartPre.
        # The documented bootstrap (see `directory` below) is that the host clones
        # the work tree in the unit's preStart, so the directory is necessarily
        # missing on the first start: without the dash the service can never come
        # up at all, and every restart fails the same way - taking the UI and the
        # REST API down with the mirror. With it, the missing directory is skipped
        # and the syncer reports the unusable work tree at runtime (one logged
        # error per tick, non-fatal) instead.
        ReadWritePaths = optional cfg.gitState.enable "-${cfg.gitState.directory}";

        # Hardening, matching the posture of nixpkgs's own technitium-dns-server module.
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        RestrictSUIDSGID = true;
        RestrictRealtime = true;
        LockPersonality = true;
        CapabilityBoundingSet = "";
        AmbientCapabilities = "";
      };
    };

    networking.firewall = mkIf cfg.openFirewall {
      allowedTCPPorts = [ cfg.port ];
    };
  };
}
