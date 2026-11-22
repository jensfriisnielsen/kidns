{
  description = "Self-hosted DNS parental controls: Technitium DNS Server + a Go glue service (scheduling, device/profile model, alerting)";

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
      # Provides pkgs.parental-dns-glue (consumed by nixos/modules/glue.nix's default
      # `package` option) from this flake's own build of the glue binary for that system.
      glueOverlayModule = system: {
        nixpkgs.overlays = [
          (final: prev: { parental-dns-glue = self.packages.${system}.glue; })
        ];
      };
    in
    flake-utils.lib.eachSystem supportedSystems (system:
      let
        pkgs = import nixpkgs { inherit system; };
      in
      {
        packages.glue = pkgs.callPackage ./pkgs/glue.nix { };
        packages.default = self.packages.${system}.glue;

        devShells.default = pkgs.mkShell {
          packages = [ pkgs.go pkgs.gopls pkgs.gotools pkgs.sqlite ];
        };

        checks.integration = import ./nixos/tests/integration.nix {
          inherit pkgs;
          inherit (pkgs) lib;
          nixosModules = [
            self.nixosModules.parental-dns
            (glueOverlayModule system)
          ];
        };
      }
    ) // {
      nixosModules.technitium = import ./nixos/modules/technitium.nix;
      nixosModules.glue = import ./nixos/modules/glue.nix;
      nixosModules.parental-dns = import ./nixos/modules/profile.nix;

      nixosConfigurations.pi-dns = nixpkgs.lib.nixosSystem {
        system = "aarch64-linux";
        modules = [
          self.nixosModules.parental-dns
          (glueOverlayModule "aarch64-linux")
          ./nixos/hosts/pi-dns/default.nix
        ];
      };
    };
}
