{ config, lib, pkgs, ... }:
with lib;
let
  cfg = config.services.kidns-technitium;
in
{
  # Thin wrapper over nixpkgs's own native `services.technitium-dns-server` module
  # (verified present in nixpkgs: nixos/modules/services/networking/technitium-dns-server.nix,
  # systemd unit with DynamicUser + CAP_NET_BIND_SERVICE only). We deliberately do not
  # reimplement or fork that module - we just turn it on with sane defaults for this project.

  options.services.kidns-technitium = {
    enable = mkEnableOption "Technitium DNS Server for the kidns stack";
  };

  config = mkIf cfg.enable {
    services.technitium-dns-server = {
      enable = true;
      # Opens 53/udp+tcp, 5380/tcp (web console/API), 53443/tcp (TLS) to the LAN - the
      # whole network's DNS needs to reach this host.
      openFirewall = true;
    };
  };
}
