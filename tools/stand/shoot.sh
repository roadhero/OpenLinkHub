#!/usr/bin/env bash
# Capture every stand dashboard fixture with headless Firefox and check the
# results. Needs no OpenLinkHub service and no hardware.
#
# Usage: tools/stand/shoot.sh [output-dir] [height]
#
# The viewport is 1024 px wide and height px tall: 600 (the default) to 768,
# the range the page fills. Use one output directory per height.
#
# Firefox is a snap here, so the profile and the output directory must be
# visible (non-hidden) paths under $HOME; the snap cannot see /tmp.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PAGE_DIR="$ROOT/static/stand"
OUT_DIR="${1:-$HOME/olh-stand-shots}"
HEIGHT="${2:-600}"
PROFILE_DIR="${STAND_FF_PROFILE:-$HOME/olh-stand-ff-profile}"
FIREFOX="${FIREFOX:-firefox}"
PORT=8765
BASE_URL="http://127.0.0.1:$PORT"

case "$HEIGHT" in
    ''|*[!0-9]*) echo "shoot: height must be a number of pixels" >&2; exit 2 ;;
esac
if [ "$HEIGHT" -lt 600 ] || [ "$HEIGHT" -gt 768 ]; then
    echo "shoot: height must be between 600 and 768" >&2
    exit 2
fi

for dir in "$OUT_DIR" "$PROFILE_DIR"; do
    case "$dir" in
        "$HOME"/*) ;;
        *) echo "shoot: $dir must be under \$HOME" >&2; exit 2 ;;
    esac
    case "$dir" in
        */.*) echo "shoot: $dir must not be a hidden path" >&2; exit 2 ;;
    esac
done

port_open() {
    python3 -c 'import socket, sys
s = socket.socket()
s.settimeout(0.5)
sys.exit(0 if s.connect_ex(("127.0.0.1", int(sys.argv[1]))) == 0 else 1)' "$PORT"
}

if port_open; then
    echo "shoot: port $PORT is already in use" >&2
    exit 2
fi

mkdir -p "$OUT_DIR" "$PROFILE_DIR"

python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$PAGE_DIR" >/dev/null 2>&1 &
SERVER_PID=$!
trap 'kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true' EXIT

ready=0
for _ in $(seq 1 50); do
    if port_open; then
        ready=1
        break
    fi
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
        break
    fi
    sleep 0.1
done
if [ "$ready" -ne 1 ]; then
    echo "shoot: the file server did not start on port $PORT" >&2
    exit 1
fi

names=()
for fixture in "$PAGE_DIR"/fixtures/*.json; do
    names+=("$(basename "$fixture" .json)")
done
names+=("unreachable")

for name in "${names[@]}"; do
    target="$OUT_DIR/$name.png"
    rm -f "$target"
    # --no-remote and a dedicated profile keep this apart from any Firefox
    # that is already open on the desktop.
    if ! timeout 90 "$FIREFOX" --headless --no-remote --profile "$PROFILE_DIR" \
        --window-size="1024,$HEIGHT" --screenshot "$target" \
        "$BASE_URL/?fixture=$name" >/dev/null 2>&1; then
        echo "shoot: Firefox failed on $name" >&2
    fi
    if [ -f "$target" ]; then
        echo "shot  $target"
    fi
done

python3 "$ROOT/tools/stand/check.py" --height "$HEIGHT" "$OUT_DIR" "${names[@]}"
