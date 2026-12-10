#!/usr/bin/env bash
# UnifiedProxy: install the node, enroll once and start its systemd/OpenRC service.
set +x
set -Eeuo pipefail
umask 077

control=""; control_key=""; node_id=""; version="latest"; token_stdin=0; replace_existing=0; replace_binding=0; already_enrolled=0
install_dir="${UNIFIEDPROXY_FLEET_INSTALL_DIR:-/usr/local/unifiedproxy-node}"
work_dir=""; token=""; restart_on_failure=0; lock_fd=""; service_manager=""; service_name=unifiedproxy-node
info() { printf '[UnifiedProxy] %s\n' "$*"; }
die() { printf '[UnifiedProxy] ERROR: %s\n' "$*" >&2; exit 1; }
service_active() {
  if [[ "$service_manager" == systemd ]]; then systemctl is-active --quiet "$service_name"
  else rc-service "$service_name" status >/dev/null 2>&1
  fi
}
service_stop() {
  if [[ "$service_manager" == systemd ]]; then systemctl stop "$service_name"
  else rc-service "$service_name" stop
  fi
}
service_start() {
  if [[ "$service_manager" == systemd ]]; then systemctl start "$service_name"
  else rc-service "$service_name" start
  fi
}
service_restart() {
  if [[ "$service_manager" == systemd ]]; then systemctl restart "$service_name"
  else rc-service "$service_name" restart
  fi
}
detect_service_manager() {
  local requested="${UNIFIEDPROXY_SERVICE_MANAGER:-}"
  if [[ -n "$requested" ]]; then
    [[ "$requested" == systemd || "$requested" == openrc ]] || die 'UNIFIEDPROXY_SERVICE_MANAGER must be systemd or openrc.'
    service_manager="$requested"
  elif command -v systemctl >/dev/null 2>&1 && systemctl show-environment >/dev/null 2>&1; then
    service_manager=systemd
  elif command -v rc-service >/dev/null 2>&1 && command -v rc-update >/dev/null 2>&1 && [[ -x /sbin/openrc-run ]]; then
    service_manager=openrc
  else
    die 'This automatic installer requires a running Linux systemd or Alpine OpenRC; use manual enrollment for Docker or other init systems.'
  fi
  export UNIFIEDPROXY_SERVICE_MANAGER="$service_manager"
}
cleanup() {
  local result=$?
  token=""
  if [[ $result -ne 0 && $restart_on_failure -eq 1 ]]; then service_start >/dev/null 2>&1 || true; fi
  [[ -z "$work_dir" ]] || rm -rf -- "$work_dir"
  return "$result"
}
trap cleanup EXIT
while [[ $# -gt 0 ]]; do
  case "$1" in
    --control|--control-key|--node-id|--version)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      case "$1" in
        --control) control="${2%/}" ;; --control-key) control_key="$2" ;;
        --node-id) node_id="$2" ;; --version) version="$2" ;;
      esac
      shift 2 ;;
    --token-stdin) token_stdin=1; shift ;;
    --replace-existing) replace_existing=1; shift ;;
    -h|--help) echo 'Usage: install-node.sh --control HTTP_OR_HTTPS_URL --control-key PUBLIC_KEY --node-id ID --token-stdin [--version TAG] [--replace-existing]'; exit 0 ;;
    *) die "Unknown option: $1" ;;
  esac
done
[[ "$(uname -s)" == Linux && $EUID -eq 0 ]] || die 'Please run this command as root on Linux.'
[[ "$install_dir" =~ ^/[A-Za-z0-9._/-]+$ && "$install_dir" != / && "$install_dir" != *'/../'* && "$install_dir" != */.. ]] || die 'Invalid installation directory.'
[[ $token_stdin -eq 1 && -n "$control" && -n "$control_key" && -n "$node_id" ]] || die 'Control URL, public key, node ID and --token-stdin are required.'
[[ "$version" == latest || "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]] || die 'Invalid release tag.'
[[ "$node_id" =~ ^[A-Za-z0-9_-]+$ && ${#node_id} -le 128 ]] || die 'Invalid node ID.'
token="$(head -c 4097)"
[[ -n "$token" && ${#token} -le 4096 && "$token" =~ ^[a-fA-F0-9]+$ ]] || die 'Invalid or missing enrollment token. Generate a fresh command in the host panel.'
detect_service_manager
[[ ! -L "$install_dir" ]] || die 'Refusing to use a symlinked node installation directory.'
mkdir -p "$install_dir"

missing=0
for dependency in curl python3 sha256sum tar gzip xz install openssl flock socat; do command -v "$dependency" >/dev/null || missing=1; done
if [[ "$service_manager" == openrc ]]; then
  for dependency in rc-service rc-update setsid; do command -v "$dependency" >/dev/null || missing=1; done
  if [[ -f /etc/alpine-release && ! -x /etc/init.d/dcron ]]; then missing=1; fi
fi
if [[ $missing -eq 1 ]]; then
  info 'Installing dependencies...'
  if command -v apt-get >/dev/null; then
    apt-get update -y </dev/null
    DEBIAN_FRONTEND=noninteractive apt-get install -y ca-certificates curl python3 coreutils tar gzip xz-utils openssl util-linux socat cron </dev/null
  elif command -v dnf >/dev/null || command -v yum >/dev/null; then
    if command -v dnf >/dev/null; then package_manager=dnf; else package_manager=yum; fi
    "$package_manager" install -y ca-certificates curl python3 coreutils tar gzip xz openssl util-linux socat cronie </dev/null
  elif command -v apk >/dev/null; then
    apk add --no-cache ca-certificates curl python3 coreutils tar gzip xz openssl util-linux-misc socat dcron </dev/null
  else die 'Install curl, python3, coreutils, tar, gzip, xz, openssl, util-linux, socat and a cron daemon, then run the command again.'; fi
fi
for dependency in curl python3 sha256sum tar gzip xz install openssl flock socat; do command -v "$dependency" >/dev/null || die "Missing required command: $dependency"; done
if [[ "$service_manager" == openrc ]]; then
  for dependency in rc-service rc-update setsid; do command -v "$dependency" >/dev/null || die "Missing OpenRC command: $dependency"; done
fi
[[ ! -L "$install_dir/.enrollment.lock" ]] || die 'Refusing to use a symlinked enrollment lock.'
exec {lock_fd}>"$install_dir/.enrollment.lock"
flock -n "$lock_fd" || die 'Another node enrollment is already in progress.'
python3 - "$control" "$control_key" <<'PY'
import base64, sys, urllib.parse
url=urllib.parse.urlsplit(sys.argv[1])
if not url.hostname or url.username or url.password or url.query or url.fragment or url.path not in ('','/') or url.scheme not in ('http','https'):
    raise SystemExit('Invalid control URL. Use the HTTP or HTTPS origin without the panel path.')
if len(base64.b64decode(sys.argv[2],validate=True))!=32: raise SystemExit('Invalid control public key.')
PY

# Re-running the same enrollment is safe. Rebinding requires an explicit choice.
data_dir="$install_dir/data"
if [[ -f "$data_dir/agent.json" ]]; then
  [[ ! -L "$data_dir" ]] || die 'Refusing to replace a symlinked node data directory.'
  set +e
  python3 - "$data_dir/agent.json" "$node_id" "$control_key" "$control" <<'PY'
import json, sys
try:
    with open(sys.argv[1]) as f: cfg=json.load(f)
except Exception:
    raise SystemExit(2)
raise SystemExit(0 if (cfg.get('nodeId'),cfg.get('controlKey'),cfg.get('controlURL','').rstrip('/')) == tuple(sys.argv[2:]) else 1)
PY
  binding_status=$?
  set -e
  if [[ $binding_status -eq 0 ]]; then
    if [[ -f "$data_dir/break-glass" ]]; then die 'Emergency takeover is active. Resume fleet management explicitly before restarting.'; fi
    token=""
    already_enrolled=1
    info 'This card matches the existing Fleet binding. The node will be updated while its identity and local data are preserved.'
  elif [[ $binding_status -eq 1 ]]; then
    info 'This server is already bound to another host.'
    info "Current binding: $(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("controlURL", "unknown"))' "$data_dir/agent.json" 2>/dev/null || printf 'unreadable')"
    info "Requested binding: $control"
    if [[ $replace_existing -ne 1 ]]; then
      [[ -r /dev/tty ]] || die 'No interactive terminal is available. Re-run with --replace-existing only if you intend to erase this node data and bind it to the new host.'
      printf '\n[1] Keep the current binding and cancel (default)\n[2] Erase local node data and bind to the new host\nSelect 1 or 2: ' >/dev/tty
      IFS= read -r choice </dev/tty || die 'Could not read the replacement choice; existing data was retained.'
      [[ "$choice" == 2 ]] || die 'Existing binding kept; no node data was changed.'
      printf 'Type REPLACE to erase all local node data and backups: ' >/dev/tty
      IFS= read -r confirmation </dev/tty || die 'Could not read confirmation; existing data was retained.'
      [[ "$confirmation" == REPLACE ]] || die 'Replacement not confirmed; existing data was retained.'
    fi
    replace_binding=1
    [[ ! -L "$install_dir/backups" ]] || die 'Refusing to replace a symlinked node backups directory.'
  else
    die 'The existing enrollment file is invalid; existing data was retained for manual recovery.'
  fi
fi

case "$(uname -m)" in
  x86_64|amd64) arch=amd64; core_arch=amd64-compatible ;;
  aarch64|arm64|armv8*) arch=arm64; core_arch=arm64 ;;
  armv7*) arch=armv7; core_arch=armv7 ;; armv6*) arch=armv6; core_arch=armv6 ;; armv5*) arch=armv5; core_arch=armv5 ;;
  i386|i486|i586|i686|x86) arch=386; core_arch=386 ;; s390x) arch=s390x; core_arch=s390x ;;
  *) die "Unsupported architecture: $(uname -m)" ;;
esac
work_dir="$(mktemp -d)"
fetch() { curl --fail --silent --show-error --location --retry 3 --connect-timeout 10 --max-time 180 --proto '=https' --proto-redir '=https' "$1" -o "$2"; }
fetch_release_asset() {
  local source="$1" destination="$2" status rc=0
  status="$(curl --silent --show-error --location --retry 3 --connect-timeout 10 --max-time 180 --proto '=https' --proto-redir '=https' --output "$destination" --write-out '%{http_code}' "$source")" || rc=$?
  if [[ $rc -ne 0 ]]; then return "$rc"; fi
  case "$status" in
    2??) return 0 ;;
    404) rm -f -- "$destination"; return 44 ;;
    *) rm -f -- "$destination"; return 22 ;;
  esac
}
if [[ "$version" == latest ]]; then
  fetch 'https://api.github.com/repos/HlONGlin/UnifiedProxy/releases/latest' "$work_dir/release.json"
  version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["tag_name"])' "$work_dir/release.json")"
  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]] || die 'Invalid release metadata.'
fi
release_base="https://github.com/HlONGlin/UnifiedProxy/releases/download/$version"
asset="node-linux-$arch.tar.gz"
info "Downloading UnifiedProxy $version ($arch)..."
if fetch_release_asset "$release_base/$asset" "$work_dir/$asset"; then
  :
else
  rc=$?
  if [[ $rc -ne 44 || "$version" == latest ]]; then
    die "Could not download the node package for $version."
  fi
  requested_version="$version"
  info "No node package is published for $requested_version; using the latest published release."
  fetch 'https://api.github.com/repos/HlONGlin/UnifiedProxy/releases/latest' "$work_dir/release.json"
  version="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["tag_name"])' "$work_dir/release.json")"
  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]] || die 'Invalid release metadata.'
  release_base="https://github.com/HlONGlin/UnifiedProxy/releases/download/$version"
  info "Downloading UnifiedProxy $version ($arch)..."
  fetch_release_asset "$release_base/$asset" "$work_dir/$asset" || die "Could not download the latest node package."
fi
fetch "$release_base/sha256sums.txt" "$work_dir/sha256sums.txt"
python3 - "$work_dir/sha256sums.txt" "$asset" > "$work_dir/node.sha256" <<'PY'
import re,sys
for line in open(sys.argv[1]):
    fields=line.split()
    if len(fields)==2 and fields[1].lstrip('*') in (sys.argv[2],'./'+sys.argv[2]) and re.fullmatch('[a-fA-F0-9]{64}',fields[0]):
        print(fields[0]+'  '+sys.argv[2]);break
else: raise SystemExit('Release checksum is missing.')
PY
(cd "$work_dir" && sha256sum --check --strict node.sha256)
tar -xOzf "$work_dir/$asset" "node-linux-$arch" > "$work_dir/node"
tar -xOzf "$work_dir/$asset" scripts/install-fleet.sh > "$work_dir/install-fleet.sh"
chmod 755 "$work_dir/node"
[[ "$("$work_dir/node" version)" == "$version" ]] || die 'The downloaded node version does not match the host release.'

# Reuse an existing core. Fresh nodes get the same pinned core as the Docker image.
core_path="$install_dir/mihomo"
if [[ $replace_binding -eq 0 && -f "$data_dir/state.json" ]]; then
  saved_core="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("settings",{}).get("corePath", ""))' "$data_dir/state.json")"
  [[ ! -x "$saved_core" ]] || core_path="$saved_core"
fi
if [[ ! -x "$core_path" ]]; then
  core_version=v1.19.33
  core_asset="mihomo-linux-$core_arch-$core_version.gz"
  core_base="https://github.com/MetaCubeX/mihomo/releases/download/$core_version"
  info "Downloading Mihomo $core_version..."
  fetch "$core_base/$core_asset" "$work_dir/$core_asset"
  # Pinned SHA256 digests from the upstream v1.19.33 release assets.
  case "$arch" in
    amd64) core_sum=386508bfb1c72c43b6a0eda73708ecdce82546581b0ebcb16366c53757c622b6 ;;
    arm64) core_sum=ba408b317080ee265c46cb923a50018c1b82cbd708551cdd46a1e3e307396187 ;;
    armv5) core_sum=5981edb813ce9cc112852ba12c0d42a5187b1b0f26cf307629f2d68719fedcb9 ;;
    armv6) core_sum=288d525db3a8bac99ee5497ca0cba3d14c8a2397c7bb5354f84d6240cf907c8d ;;
    armv7) core_sum=c8a8f9bcaab914269fbdca7569e4a9f024cc667ecf12eb43e8ccdc01b3731604 ;;
    386) core_sum=e5580e1b8484e484936b0cefb14f22e9c6e86028c64e14824858fdb5eeedbd3e ;;
    s390x) core_sum=cfc5b164b8f15779ca045ccbf9932b6c3b1813647cf793de1db3406571d11efb ;;
  esac
  printf '%s  %s\n' "$core_sum" "$core_asset" > "$work_dir/core.sha256"
  (cd "$work_dir" && sha256sum --check --strict core.sha256)
  gzip -dc "$work_dir/$core_asset" > "$work_dir/mihomo"
  chmod 755 "$work_dir/mihomo"
  "$work_dir/mihomo" -v >/dev/null
fi

if [[ $replace_binding -eq 1 ]]; then
  restart_on_failure=0
  service_stop || die 'Could not stop the existing node service; existing data was retained.'
  [[ ! -L "$data_dir" ]] || die 'Refusing to remove a symlinked node data directory.'
  [[ ! -L "$install_dir/backups" ]] || die 'Refusing to remove a symlinked node backups directory.'
  rm -rf -- "$data_dir" "$install_dir/backups"
  mkdir -m 700 -- "$data_dir"
  info 'Old host binding, node settings, inbounds, client data, identities and local backups were erased.'
  info 'The old host will retain its node card as offline until it is removed there.'
elif service_active; then
  restart_on_failure=1
  service_stop
fi
if [[ -f "$data_dir/state.json" ]]; then
  backup="$install_dir/backups/pre-enroll-$(date +%Y%m%d-%H%M%S)-$$.tar.gz"
  mkdir -p "$install_dir/backups"
  tar -czf "$backup" -C "$install_dir" data
  info "Existing data backed up to $backup"
fi
node_sum="$(sha256sum "$work_dir/node")"; node_sum="${node_sum%% *}"
bash "$work_dir/install-fleet.sh" node "$work_dir/node" "$node_sum"
if [[ -f "$work_dir/mihomo" ]]; then install -m 755 "$work_dir/mihomo" "$core_path"; fi
if [[ ! -f "$data_dir/state.json" ]]; then
  password="$(openssl rand -hex 24)"
  printf '%s' "$password" | "$install_dir/node" configure --data-dir "$data_dir" --listen-ip 127.0.0.1 --port 2053 --username admin --password-stdin --core-path "$core_path" >/dev/null
  password=""
else
  "$install_dir/node" configure --data-dir "$data_dir" --core-path "$core_path" >/dev/null
fi
if [[ $already_enrolled -eq 0 ]]; then
  printf '%s' "$token" | "$install_dir/node" agent join --data-dir "$data_dir" --control "$control" --control-key "$control_key" --token-stdin
  token=""
else
  info 'Existing Fleet identity and binding were kept; the new enrollment token was not used.'
fi
service_restart
service_active || die "Node startup failed; inspect $([[ "$service_manager" == systemd ]] && printf 'journalctl -u unifiedproxy-node' || printf 'rc-service unifiedproxy-node status and /var/log/unifiedproxy-node.log')."
restart_on_failure=0
if [[ $already_enrolled -eq 1 ]]; then
  info 'Node updated and started. Return to the host panel and wait for its heartbeat.'
else
  info 'Installed, enrolled and started. Return to the host panel and wait for its heartbeat.'
fi
