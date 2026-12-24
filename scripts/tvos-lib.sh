#!/bin/bash
# Shared tvOS tunnel lifecycle, sourced by tvos-install.sh / tvos-uninstall.sh.
#
# tvos_tunnel_open starts a tunnel for this job, waits until it answers and
# sets RSD_ADDR and RSD_PORT. The tunnel is closed when the caller exits, so a
# job never inherits a dead tunnel or one to a different Apple TV.
#
# Requires: VENV_PY, SCRIPT_DIR, DEVICE_IDENTIFIER, DEVICE_IP, DEVICE_PORT.

tvos_tunnel_open() {
    local pid
    RSD_ENDPOINT_FILE="$(mktemp)"
    "$VENV_PY" "$SCRIPT_DIR/tvos-tunnel.py" \
        --udid "$DEVICE_IDENTIFIER" --address "$DEVICE_IP" --port "$DEVICE_PORT" \
        --endpoint-file "$RSD_ENDPOINT_FILE" &
    pid=$!
    # shellcheck disable=SC2064  # expand now: these are this tunnel's values
    trap "kill $pid 2>/dev/null || true; rm -f '$RSD_ENDPOINT_FILE'" EXIT
    for _ in $(seq 1 90); do
        # shellcheck disable=SC2034  # RSD_ADDR and RSD_PORT are for the caller
        if read -r RSD_ADDR RSD_PORT < "$RSD_ENDPOINT_FILE" || [ -n "${RSD_PORT:-}" ]; then
            echo "Connected to the Apple TV."
            return 0
        fi
        if ! kill -0 "$pid" 2>/dev/null; then break; fi
        sleep 1
    done
    echo "Could not connect to the Apple TV. Check that it is on and online, then pair it again if this continues." >&2
    return 1
}
