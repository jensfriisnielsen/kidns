{ lib, buildGoModule, ... }:

buildGoModule rec {
  pname = "kidns";
  version = "0.1.0";

  src = lib.cleanSource ../kidns;

  vendorHash = "sha256-Ysvi76DkFAJZ6vzRtpB2Qu6G+5omW6Y5+2Ps6Kc06z8=";

  # Keeps the result a static binary with no libc/cgo dependency, which also makes
  # cross-compiling to aarch64-linux from an x86_64 dev machine straightforward.
  env.CGO_ENABLED = 0;

  subPackages = [ "cmd/kidns" ];

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  meta = with lib; {
    description = "Scheduler, alerter, REST API and mobile UI glue for Technitium-based DNS parental controls";
    license = licenses.mit; # NOTE: pick whatever license you actually want for your own code.
    mainProgram = "kidns";
  };
}
