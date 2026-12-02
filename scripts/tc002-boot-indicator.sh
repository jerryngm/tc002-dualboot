#!/bin/sh
# Show an unmistakable USB vs NOR rootfs boot indicator on the TC002 LED matrix.
PATH="/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH

STAMP="/tmp/boot-indicator.done"
if [ -f "$STAMP" ]; then
  exit 0
fi
if ! mkdir /tmp/boot-indicator.lock 2>/dev/null; then
  exit 0
fi
trap 'rmdir /tmp/boot-indicator.lock 2>/dev/null || true' EXIT

if [ -f "$STAMP" ]; then
  exit 0
fi

http_req() {
  method="$1"
  path="$2"
  body="$3"
  len="${#body}"
  resp="$( (print -n "${method} ${path} HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nContent-Length: ${len}\r\nConnection: close\r\n\r\n${body}"; sleep 1) | nc 127.0.0.1 80 2>/dev/null )"
  echo "$resp" | grep -q "200 OK"
}

ready=0
i=0
while [ "$i" -lt 30 ]; do
  if wget http://127.0.0.1/api/v1/device -O - -q >/dev/null 2>&1; then
    ready=1
    break
  fi
  i=$((i + 1))
  sleep 2
done

if [ "$ready" -ne 1 ]; then
  echo "boot-indicator: awtrix-linux HTTP API not ready after 60s"
  exit 1
fi

sleep 2

if [ -f /etc/usb-booted ]; then
  ind_body='{"on":true,"color":"#00D0FF"}'
  notif_body='{"text":"USB","textColor":"#00D0FF"}'
  label="USB"
else
  ind_body='{"on":false}'
  notif_body='{"text":"NOR","textColor":"#FF9900"}'
  label="NOR"
fi

ok=1
if ! http_req "PUT" "/api/v1/indicators/3" "$ind_body"; then
  echo "boot-indicator: indicator PUT failed (${label})"
  ok=0
fi
if ! http_req "POST" "/api/v1/notifications" "$notif_body"; then
  echo "boot-indicator: notification POST failed (${label})"
  ok=0
fi

if [ "$ok" -eq 1 ]; then
  touch "$STAMP"
  echo "boot-indicator: applied ${label} indicator"
  exit 0
fi
exit 1
