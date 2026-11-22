{ config, pkgs, lib, ... }:
{
  imports = [ ./hardware-configuration.nix ];

  services.parental-dns.enable = true;

  # --- Fill these in for your actual setup ---

  # Your existing ntfy endpoint (assumed already running, per the brief).
  services.parental-dns-glue.ntfyUrl = "https://CHANGE-ME.example.ts.net";
  services.parental-dns-glue.ntfyTopic = "CHANGE-ME-topic";

  # Root-owned, mode 0400 file outside git. See README.md "Secrets" section for its format
  # and how to create it. Defaults to /etc/parental-dns-glue/secrets.env if you don't set
  # this explicitly - either way, create that file by hand on the Pi, never in this repo.
  # services.parental-dns-glue.secretsFile = "/etc/parental-dns-glue/secrets.env";

  networking.hostName = "pi-dns";

  # NOTE(verify): networking beyond hostName (interface config, whether you use DHCP or a
  # static address for the Pi itself, SSH access, your user account, Tailscale service
  # enablement if you want it managed by this same flake rather than installed manually,
  # the bootloader for your particular Pi/NixOS-on-ARM image, timezone, etc.) is
  # intentionally NOT filled in here - it depends on how you already provision NixOS on
  # this Pi and wasn't part of the settled scope. Fill in what your base image needs.

  system.stateVersion = "24.11"; # NOTE(verify): set to whatever your installed NixOS release actually is.
}
