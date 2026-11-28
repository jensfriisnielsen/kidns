{ config, pkgs, lib, ... }:
{
  imports = [ ./hardware-configuration.nix ];

  services.kidns.enable = true;

  # --- Fill these in for your actual setup ---

  # Your existing ntfy endpoint (assumed already running, per the brief).
  services.kidns-glue.ntfyUrl = "https://CHANGE-ME.example.ts.net";
  services.kidns-glue.ntfyTopic = "CHANGE-ME-topic";

  # Root-owned, mode 0400 file outside git. See README.md "Secrets" section for its format
  # and how to create it. Defaults to /etc/kidns-glue/secrets.env if you don't set
  # this explicitly - either way, create that file by hand on the Pi, never in this repo.
  # services.kidns-glue.secretsFile = "/etc/kidns-glue/secrets.env";

  # Optional: put human names on the devices seen in Technitium's query log by
  # listing your tailnet. Mint a read-only token (devices:read) in the Tailscale
  # admin console, write it to a root-only file, and point apiTokenFile at it.
  # NOTE(verify): confirm this path once you create the secret (e.g. via sops) -
  # it is handed to the service via systemd LoadCredential, so the token never
  # lands on the argv or the process environment.
  # services.kidns-glue.tailscale = {
  #   # tailnet = "-";  # "-" = the token's own tailnet
  #   apiTokenFile = "/run/secrets/kidns-tailscale-token";  # NOTE(verify)
  # };

  networking.hostName = "kidns";

  # NOTE(verify): networking beyond hostName (interface config, whether you use DHCP or a
  # static address for the Pi itself, SSH access, your user account, Tailscale service
  # enablement if you want it managed by this same flake rather than installed manually,
  # the bootloader for your particular Pi/NixOS-on-ARM image, timezone, etc.) is
  # intentionally NOT filled in here - it depends on how you already provision NixOS on
  # this Pi and wasn't part of the settled scope. Fill in what your base image needs.

  system.stateVersion = "24.11"; # NOTE(verify): set to whatever your installed NixOS release actually is.
}
