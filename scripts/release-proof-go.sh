#!/usr/bin/env bash
# Internal launcher. The proof starts it with an empty environment and sends
# NUL-delimited assignments on stdin so proxy credentials stay out of argv.
set -euo pipefail
while IFS= read -r -d '' setting; do
  export "$setting"
done
exec env "$@"
