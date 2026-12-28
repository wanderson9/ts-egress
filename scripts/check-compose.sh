#!/bin/sh
# Inspect the actual service settings. The smoke test overrides all host ports.
set -eu
file=${1:?expected a Compose file}
image=${2:?expected an image reference}
# shellcheck disable=SC2086
config=$(${COMPOSE:-docker compose} -p ts-egress-check -f "$file" config --format json)
printf '%s\n' "$config" | jq -e --arg image "$image" '
    (.services | keys) == ["ts-egress"] and
    (.networks.gateway.driver == "bridge") and
    (.volumes["ts-egress-data"] |
        .name == "ts-egress-check_ts-egress-data" and
        (.external != true) and (.driver_opts | length == 0)) and
    (.services["ts-egress"] |
        .image == $image and
        ($image == "ts-egress:local" or .build == null) and
        .read_only == true and .privileged != true and
        .cap_drop == ["ALL"] and (.cap_add | length == 0) and
        (.security_opt | index("no-new-privileges:true") != null) and
        (.devices | length == 0) and .network_mode == null and
        (.networks | keys) == ["gateway"] and
        .command == null and .entrypoint == null and
        (.volumes | length == 1 and .[0].type == "volume" and
          .[0].source == "ts-egress-data" and .[0].target == "/data") and
        (.ports | map([.target, (.published | tostring), .protocol, .host_ip]) | sort) ==
          [[80, "80", "tcp", null], [443, "443", "tcp", null], [8080, "8080", "tcp", "127.0.0.1"]])
' >/dev/null || { echo "Unexpected port, image, privilege, network or volume in $file" >&2; exit 1; }
