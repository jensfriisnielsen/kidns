{
  description = "kidns: self-hosted DNS parental controls (Technitium DNS Server + a Go glue service for scheduling, device/profile model, alerting)";

  inputs = {
    # NOTE(verify): pin to whatever nixos-unstable/24.11 rev you actually want on a real
    # machine, then run `nix flake lock` / `nix flake update` there to produce flake.lock.
    # We deliberately do not ship a flake.lock from this environment (no nix available here
    # to generate one honestly).
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    let
      supportedSystems = [ "x86_64-linux" "aarch64-linux" ];
    in
    flake-utils.lib.eachSystem supportedSystems (system:
      let
        pkgs = import nixpkgs { inherit system; overlays = [ self.overlays.default ]; };
      in
      {
        packages.kidns = pkgs.kidns;
        packages.default = self.packages.${system}.kidns;

        devShells.default = pkgs.mkShell {
          packages = [ pkgs.go pkgs.gopls pkgs.gotools pkgs.sqlite ];
        };

        checks.integration = import ./nixos/tests/integration.nix {
          inherit pkgs;
          inherit (pkgs) lib;
          nixosModules = [ self.nixosModules.default ];
        };
      }
    ) // {
      # Provides pkgs.kidns, consumed by nixos/modules/glue.nix's default `package`
      # option. System-agnostic (keyed off `prev.system` via callPackage), so it works
      # for any system a consuming flake targets, not just the ones built in CI here.
      overlays.default = final: prev: {
        kidns = prev.callPackage ./pkgs/kidns.nix { };
      };

      # Granular modules - compose these yourself if you want fewer than the full stack
      # (e.g. just Technitium, with your own glue/alternative).
      nixosModules.technitium = import ./nixos/modules/technitium.nix;
      nixosModules.glue = import ./nixos/modules/glue.nix;
      nixosModules.kidns = import ./nixos/modules/profile.nix;

      # The one-line way to consume this from another flake: adds the full kidns stack
      # (services.kidns.enable) and the overlay providing pkgs.kidns, so a consuming
      # flake only needs `kidns.nixosModules.default` in its `modules` list - see
      # README.md's "Using this as a flake input" section.
      nixosModules.default = {
        imports = [ self.nixosModules.kidns ];
        nixpkgs.overlays = [ self.overlays.default ];
      };

      # This flake's own reference/dev host - not meant to be deployed as-is (see
      # nixos/hosts/kidns/hardware-configuration.nix's placeholder comment). Real
      # installs should live in your own flake, consuming nixosModules.default.
      nixosConfigurations.kidns = nixpkgs.lib.nixosSystem {
        system = "aarch64-linux";
        modules = [
          self.nixosModules.default
          ./nixos/hosts/kidns/default.nix
        ];
      };
    };
}
