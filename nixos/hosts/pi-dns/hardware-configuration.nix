# PLACEHOLDER - this is not a real hardware-configuration.nix.
#
# On the actual Raspberry Pi, after installing NixOS, run:
#
#   nixos-generate-config --root /mnt   (during install)
#   # or, on an already-installed system:
#   nixos-generate-config
#
# and replace this entire file with the one it writes (it will contain real filesystem
# UUIDs, the correct boot loader / device tree config for your specific Pi model and SD
# card or SSD, and detected kernel modules). Do not attempt to hand-write fake UUIDs here
# and deploy against them - it will not boot.
{ config, lib, pkgs, modulesPath, ... }:
{
  imports = [ ];
}
