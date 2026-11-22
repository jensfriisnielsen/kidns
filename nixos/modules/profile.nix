{ config, lib, pkgs, ... }:
with lib;
let
  cfg = config.services.kidns;
in
{
  imports = [ ./technitium.nix ./glue.nix ];

  options.services.kidns = {
    enable = mkEnableOption "the kidns stack (Technitium DNS Server + glue service), composed";
  };

  config = mkIf cfg.enable {
    services.kidns-technitium.enable = true;
    services.kidns-glue.enable = true;
    services.kidns-glue.technitiumApiUrl = mkDefault "http://127.0.0.1:5380";
  };
}
