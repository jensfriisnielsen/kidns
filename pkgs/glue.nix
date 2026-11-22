{ lib, buildGoModule, ... }:

buildGoModule rec {
  pname = "parental-dns-glue";
  version = "0.1.0";

  src = lib.cleanSource ../glue;

  # NOTE(verify): this is a placeholder. On a real machine with network access, run
  # `go mod tidy` inside glue/ to generate go.sum, then `nix build .#glue` once - the
  # build will fail with the correct vendorHash in its error message; paste that in here.
  # (Using lib.fakeHash deliberately so the first build attempt fails loudly with the
  # right value, rather than silently succeeding against a wrong hash.)
  vendorHash = lib.fakeHash;

  # Keeps the result a static binary with no libc/cgo dependency, which also makes
  # cross-compiling to aarch64-linux from an x86_64 dev machine straightforward.
  env.CGO_ENABLED = 0;

  subPackages = [ "cmd/glue" ];

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  meta = with lib; {
    description = "Scheduler, alerter, REST API and mobile UI glue for Technitium-based DNS parental controls";
    license = licenses.mit; # NOTE: pick whatever license you actually want for your own code.
    mainProgram = "glue";
  };
}
