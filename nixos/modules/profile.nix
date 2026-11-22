{ config, lib, pkgs, ... }:
with lib;
let
  cfg = config.services.parental-dns;
in
{
  imports = [ ./technitium.nix ./glue.nix ];

  options.services.parental-dns = {
    enable = mkEnableOption "the parental-dns stack (Technitium DNS Server + glue service), composed";
  };

  config = mkIf cfg.enable {
    services.parental-dns-technitium.enable = true;
    services.parental-dns-glue.enable = true;
    services.parental-dns-glue.technitiumApiUrl = mkDefault "http://127.0.0.1:5380";
  };
}
