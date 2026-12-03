#!/usr/bin/env bash
# Deprecated wrapper: superseded by the cross-platform Go CLI `tc002-tool`.

cat >&2 <<'EOF'
DEPRECATED: scripts/tc002-dualboot-install.sh has been retired.

Use the cross-platform Go CLI `tc002-tool` (under `host/tc002-tool`) and the
flashable `tc002-usb-boot.img.xz` workflow instead:
  - Host CLI & build instructions: host/tc002-tool/README.md
  - Step-by-step setup guide:      docs/tc002-brand-new-dualboot-guide.md

(Historical prototype scripts have been archived under `scripts/dev/`.)
EOF

exit 1
