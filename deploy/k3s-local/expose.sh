#!/usr/bin/env bash
# Make the local hub reachable from every browser on this machine
# (deploy/k3s-local/README.md "Reaching the hub from a browser").
#
# k3s's load balancer forwards ports 80/443 with firewall rules, not a
# listening socket, and only for IPv4. So:
#   - Windows browsers (and VS Code's browser) can't reach it: WSL2 only
#     forwards Windows localhost to ports something in WSL listens on;
#   - anything that tries [::1] first is refused.
# This runs a small relay (socat) listening on 443, IPv4 and IPv6, that
# hands each connection to 127.0.0.1:443, where k3s takes over.
#
#   expose.sh          start the relay in the background
#   expose.sh stop     stop it
#   expose.sh status
#
# Binding port 443 needs either root or a one-time sysctl (persisted):
#   echo 'net.ipv4.ip_unprivileged_port_start=443' | sudo tee /etc/sysctl.d/90-public-pool-dev.conf
#   sudo sysctl --system
set -euo pipefail

PORT=443
STATE="${XDG_RUNTIME_DIR:-/tmp}/public-pool-expose.pid"

running() { [[ -f "${STATE}" ]] && kill -0 "$(cat "${STATE}")" 2>/dev/null; }

case "${1:-start}" in
  stop)
    if running; then kill "$(cat "${STATE}")" && rm -f "${STATE}" && echo "stopped"; else echo "not running"; fi
    exit 0 ;;
  status)
    if running; then echo "running (pid $(cat "${STATE}"))"; else echo "not running"; fi
    exit 0 ;;
  start) ;;
  *) echo "usage: $0 [start|stop|status]" >&2; exit 2 ;;
esac

command -v socat >/dev/null || { echo "socat is needed: sudo apt-get install socat" >&2; exit 2; }
if running; then echo "already running (pid $(cat "${STATE}"))"; exit 0; fi
floor="$(sysctl -n net.ipv4.ip_unprivileged_port_start)"
if (( floor > PORT )) && [[ "$(id -u)" != 0 ]]; then
  cat >&2 <<EOF
Port ${PORT} is privileged here (net.ipv4.ip_unprivileged_port_start=${floor}).
Allow it once (persists across reboots), in a normal terminal:

  echo 'net.ipv4.ip_unprivileged_port_start=443' | sudo tee /etc/sysctl.d/90-public-pool-dev.conf
  sudo sysctl --system

then run this script again.
EOF
  exit 1
fi

# Dual-stack listener -> IPv4 loopback, where k3s's rules forward to Traefik.
nohup socat "TCP6-LISTEN:${PORT},ipv6only=0,reuseaddr,fork" "TCP4:127.0.0.1:${PORT}" >/dev/null 2>&1 &
echo $! > "${STATE}"
sleep 1
if running; then
  echo "relay listening on port ${PORT} (pid $(cat "${STATE}")); stop with: $0 stop"
else
  rm -f "${STATE}"; echo "relay failed to start" >&2; exit 1
fi
