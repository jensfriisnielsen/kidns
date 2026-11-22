# NixOS VM integration test, modeled on nixpkgs's own nixosTests.technitium-dns-server
# (boot -> wait for ports -> exercise the API). Run via `nix flake check`.
#
# Several steps below are marked TODO(verify) because they depend on details that need
# confirming against a live Technitium instance / the compiled glue binary, which wasn't
# possible in the environment this was written in (no nix/go available). Treat this as a
# strong first draft, not a test known to currently pass.
{ pkgs, lib, nixosModules }:

pkgs.testers.nixosTest {
  name = "parental-dns-integration";

  nodes.machine = { config, pkgs, ... }: {
    imports = nixosModules;

    services.parental-dns.enable = true;
    services.parental-dns-glue.ntfyUrl = "http://127.0.0.1:9999";
    services.parental-dns-glue.ntfyTopic = "test";

    # Test-only stub secrets file. NEVER do this on a real deploy - see glue.nix's
    # secretsFile option docs; on a real machine this file is created by hand, root-owned,
    # mode 0400, outside git.
    environment.etc."parental-dns-glue/secrets.env" = {
      text = ''
        TECHNITIUM_API_TOKEN=test-token-placeholder
        GLUE_SHARED_PASSWORD_HASH=${builtins.hashString "sha256" "test-password"}
      '';
      mode = "0444"; # relaxed only because this is a throwaway test VM
    };
    services.parental-dns-glue.secretsFile = "/etc/parental-dns-glue/secrets.env";

    # Trivial stub "ntfy" endpoint for step 7 (alert dedup), so the test doesn't need a
    # real ntfy instance.
    systemd.services.ntfy-stub = {
      wantedBy = [ "multi-user.target" ];
      serviceConfig.ExecStart = "${pkgs.python3}/bin/python3 -m http.server 9999 --directory /tmp";
    };

    networking.firewall.enable = false;

    environment.systemPackages = [ pkgs.curl pkgs.jq pkgs.dig ];
  };

  testScript = ''
    machine.start()
    machine.wait_for_unit("technitium-dns-server.service")
    machine.wait_for_unit("parental-dns-glue.service")
    machine.wait_for_open_port(53)
    machine.wait_for_open_port(5380)
    machine.wait_for_open_port(8080)

    with subtest("step 2: Technitium first-run bootstrap"):
        # TODO(verify): Technitium's actual non-interactive first-run bootstrap mechanics
        # for the bare-metal/nixpkgs package path (the default admin/admin login is
        # documented for the Docker image's env-var bootstrap; whether a fresh
        # nixpkgs-packaged instance behaves identically is NOT confirmed). Adjust this
        # before relying on the test.
        machine.succeed(
            "curl -sf 'http://127.0.0.1:5380/api/user/login?user=admin&pass=admin&includeInfo=true' "
            "-o /tmp/login.json"
        )
        machine.succeed("jq -e '.token' /tmp/login.json > /tmp/token.txt")

    with subtest("step 3: create profile + device via glue API, verify Technitium config"):
        # TODO(verify): exact glue REST API request/response bodies - this is the intended
        # shape per internal/api/profiles.go and internal/api/devices.go, not yet
        # compile-verified.
        machine.succeed(
            "curl -sf -X POST http://127.0.0.1:8080/api/v1/login "
            "-H 'Content-Type: application/json' "
            "-d '{\"password\":\"test-password\"}' -c /tmp/cookies.txt"
        )
        machine.succeed(
            "curl -sf -X POST http://127.0.0.1:8080/api/v1/profiles -b /tmp/cookies.txt "
            "-H 'Content-Type: application/json' "
            "-d '{\"name\":\"kids-test\",\"technitium_group\":\"pc-kids-test\"}'"
        )
        machine.succeed(
            "curl -sf -X POST http://127.0.0.1:8080/api/v1/devices -b /tmp/cookies.txt "
            "-H 'Content-Type: application/json' "
            "-d '{\"name\":\"test-device\",\"ip\":\"127.0.0.1\",\"profile_id\":1}'"
        )
        machine.succeed(
            "curl -sf \"http://127.0.0.1:5380/api/apps/config/get?name=Advanced%20Blocking&token=$(cat /tmp/token.txt)\" "
            "| grep -q pc-kids-test"
        )

    with subtest("step 4: DNS resolution behaves (blocked vs allowed)"):
        # TODO(verify): depends on seeding the test profile with a real blocklist/custom
        # blocked domain first; left as a manual follow-up pending step 3's Advanced
        # Blocking config shape being confirmed against the real app.
        machine.succeed("dig @127.0.0.1 example.com +short")

    with subtest("step 5: schedule boundary flip"):
        machine.succeed(
            "curl -sf -X PUT http://127.0.0.1:8080/api/v1/profiles/1/schedule -b /tmp/cookies.txt "
            "-H 'Content-Type: application/json' "
            "-d '{\"windows\":[]}'"
        )
        machine.sleep(35) # one scheduler tick past default scheduleTickInterval
        machine.succeed(
            "curl -sf http://127.0.0.1:8080/api/v1/profiles/1/status -b /tmp/cookies.txt "
            "| grep -q '\"enable_blocking\":true'"
        )

    with subtest("step 6: kill switch"):
        machine.succeed(
            "curl -sf -X POST http://127.0.0.1:8080/api/v1/killswitch -b /tmp/cookies.txt "
            "-H 'Content-Type: application/json' -d '{\"minutes\":5,\"reason\":\"test\"}'"
        )
        machine.succeed(
            "curl -sf http://127.0.0.1:8080/api/v1/profiles/1/status -b /tmp/cookies.txt "
            "| grep -q '\"enable_blocking\":false'"
        )
        machine.succeed("curl -sf -X DELETE http://127.0.0.1:8080/api/v1/killswitch -b /tmp/cookies.txt")

    with subtest("step 7: ntfy alert + dedup"):
        # TODO(verify): requires Technitium's query-log app to actually be logging queries
        # and the alerter's poll interval to have elapsed with a genuinely blocked query in
        # the window; this is a sketch of the assertion shape, not a verified-passing test.
        machine.sleep(20)
        print("TODO(verify): assert exactly one POST reached the ntfy stub on :9999")
  '';
}
