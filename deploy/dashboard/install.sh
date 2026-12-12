#!/usr/bin/env bash
# Run from the trusted Control release, not the writable Homepage config.
set -euo pipefail
cd "$(dirname "$0")"
exec /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root /usr/bin/python3 -I installer.py "$@"
