{ lib, buildGoModule, ... }:

buildGoModule rec {
  pname = "parental-dns-glue";
  version = "0.1.0";

  src = lib.cleanSource ../glue;

  vendorHash = "sha256-FxgeYuorQgdiU2go/9y3rTAFkdf5I16rSRXLX/9XWQQ=";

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
