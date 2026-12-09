#!/usr/bin/env bash
set -euo pipefail

LIBRARY_DIR="${SPINE_LIBRARY_DIR:-/data/library}"
COVERS_DIR="${SPINE_COVERS_DIR:-/data/covers}"
CACHE_DIR="${SPINE_CACHE_DIR:-/data/cache}"

mkdir -p "$LIBRARY_DIR" "$COVERS_DIR" "$CACHE_DIR"

if [ "$(id -u)" -eq 0 ] && [ -n "${PUID:-}" ] && [ "${PUID}" != "0" ]; then
    PGID="${PGID:-100}"

    if ! getent group "$PGID" >/dev/null 2>&1; then
        if getent group spine >/dev/null 2>&1; then
            groupmod -o -g "$PGID" spine
        else
            groupadd -g "$PGID" spine
        fi
    fi

    if ! getent passwd "$PUID" >/dev/null 2>&1; then
        if getent passwd spine >/dev/null 2>&1; then
            usermod -o -u "$PUID" -g "$PGID" spine
        else
            useradd -M -N -s /usr/sbin/nologin -u "$PUID" -g "$PGID" spine
        fi
    fi

    target_owner="${PUID}:${PGID}"
    for dir in /data "$LIBRARY_DIR" "$COVERS_DIR" "$CACHE_DIR"; do
        if [ -d "$dir" ]; then
            current_owner="$(stat -c '%u:%g' "$dir")"
            if [ "$current_owner" != "$target_owner" ]; then
                chown "$target_owner" "$dir"
            fi
        fi
    done

    exec gosu "$target_owner" /usr/local/bin/spine "$@"
fi

exec /usr/local/bin/spine "$@"
