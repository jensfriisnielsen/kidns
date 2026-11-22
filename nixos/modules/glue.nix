{ config, lib, pkgs, ... }:
with lib;
let
  cfg = config.services.parental-dns-glue;
in
{
  options.services.parental-dns-glue = {
    enable = mkEnableOption "the parental-dns glue service (scheduler, alerter, REST API + mobile UI)";

    package = mkOption {
      type = types.package;
      default = pkgs.parental-dns-glue or (throw ''
        services.parental-dns-glue.package was not set, and pkgs.parental-dns-glue is not
        available (no overlay providing it). Either:
          - consume this flake's nixosModules.parental-dns via nixosConfigurations.pi-dns
            (which already wires an overlay providing pkgs.parental-dns-glue), or
          - set this option explicitly, e.g.
            services.parental-dns-glue.package = myFlakeInputs.self.packages.${pkgs.system}.glue;
      '');
      defaultText = literalExpression "pkgs.parental-dns-glue";
      description = "The parental-dns-glue package (built from ../../pkgs/glue.nix) to run.";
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
      default = "parental-dns-glue";
      description = "Name under /var/lib used for StateDirectory (holds the SQLite database at $STATE_DIRECTORY/glue.db).";
    };

    technitiumApiUrl = mkOption {
      type = types.str;
      default = "http://127.0.0.1:5380";
      description = "Base URL of the local Technitium DNS Server REST API.";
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
      default = "/etc/parental-dns-glue/secrets.env";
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
      default = "30s";
      description = "Go duration string: how often the scheduler re-evaluates weekly windows/overrides/kill switch against Technitium.";
    };

    logPollInterval = mkOption {
      type = types.str;
      default = "15s";
      description = "Go duration string: how often the alerter polls Technitium's query log for ntfy alerting.";
    };

    extraEnvironment = mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = "Extra environment variables passed to the glue service - escape hatch for options not yet modeled here.";
    };
  };

  config = mkIf cfg.enable {
    systemd.services.parental-dns-glue = {
      description = "parental-dns glue service (scheduler, alerter, REST API + mobile UI)";
      wantedBy = [ "multi-user.target" ];
      wants = [ "technitium-dns-server.service" "network-online.target" ];
      after = [ "technitium-dns-server.service" "network-online.target" ];

      environment = {
        GLUE_LISTEN_ADDRESS = cfg.listenAddress;
        GLUE_PORT = toString cfg.port;
        GLUE_TECHNITIUM_API_URL = cfg.technitiumApiUrl;
        GLUE_NTFY_URL = cfg.ntfyUrl;
        GLUE_NTFY_TOPIC = cfg.ntfyTopic;
        GLUE_SCHEDULE_TICK_INTERVAL = cfg.scheduleTickInterval;
        GLUE_LOG_POLL_INTERVAL = cfg.logPollInterval;
      } // cfg.extraEnvironment;

      serviceConfig = {
        ExecStart = "${cfg.package}/bin/glue serve --db $STATE_DIRECTORY/glue.db --credentials-file $CREDENTIALS_DIRECTORY/secrets";
        DynamicUser = true;
        StateDirectory = cfg.stateDirectory;
        LoadCredential = [ "secrets:${cfg.secretsFile}" ];
        Restart = "always";
        RestartSec = "5s";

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
