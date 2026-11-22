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
      # Provides pkgs.kidns (consumed by nixos/modules/glue.nix's default `package`
      # option) from this flake's own build of the kidns binary for that system.
      kidnsOverlayModule = system: {
        nixpkgs.overlays = [
          (final: prev: { kidns = self.packages.${system}.kidns; })
        ];
      };
    in
    flake-utils.lib.eachSystem supportedSystems (system:
      let
        pkgs = import nixpkgs { inherit system; };
      in
      {
        packages.kidns = pkgs.callPackage ./pkgs/kidns.nix { };
        packages.default = self.packages.${system}.kidns;

        devShells.default = pkgs.mkShell {
          packages = [ pkgs.go pkgs.gopls pkgs.gotools pkgs.sqlite ];
        };

        checks.integration = import ./nixos/tests/integration.nix {
          inherit pkgs;
          inherit (pkgs) lib;
          nixosModules = [
            self.nixosModules.kidns
            (kidnsOverlayModule system)
          ];
        };
      }
    ) // {
      nixosModules.technitium = import ./nixos/modules/technitium.nix;
      nixosModules.glue = import ./nixos/modules/glue.nix;
      nixosModules.kidns = import ./nixos/modules/profile.nix;

      nixosConfigurations.kidns = nixpkgs.lib.nixosSystem {
        system = "aarch64-linux";
        modules = [
          self.nixosModules.kidns
          (kidnsOverlayModule "aarch64-linux")
          ./nixos/hosts/kidns/default.nix
        ];
      };
    };
}
