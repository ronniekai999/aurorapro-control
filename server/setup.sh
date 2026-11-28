#!/usr/bin/env bash
#
# setup.sh: prepare a fresh Ubuntu server and start the media stack in Docker.
# Aurora isn't touched; it stays native on the host.
#
# Run it from the folder that holds this script, docker-compose.yml and Caddyfile:
#   sudo ./setup.sh
#
# Pass your domain (and any other override) in front of the command:
#   sudo DOMAIN=example.org ./setup.sh
#   sudo DOMAIN=example.org DATA_ROOT=/mnt/storage ./setup.sh
# Re-runs read your settings from /opt/mediastack/.env, so plain ./setup.sh
# is enough after the first time.
#
# Safe to re-run: finished steps are skipped and .env is never overwritten.

set -Eeuo pipefail

STACK_DIR="${STACK_DIR:-/opt/mediastack}"      # compose project

# On a re-run, take settings from the existing .env unless they're given on the
# command line, so "./setup.sh" alone keeps your domain and folders.
if [[ -f "$STACK_DIR/.env" ]]; then
  for _v in APPDATA DATA_ROOT ADMIN_BIND DOMAIN EMBY_HOST PLEX_HOST DASH_HOST DASH_USER VPN_HOST; do
    if [[ -z "${!_v:-}" ]]; then
      _val="$({ sed -n "s/^${_v}=//p" "$STACK_DIR/.env" || true; } | head -n1)"
      if [[ -n "$_val" ]]; then printf -v "$_v" '%s' "$_val"; fi
    fi
  done
  unset _v _val
fi

APPDATA="${APPDATA:-/srv/appdata}"             # app configs and databases (local disk only)
DATA_ROOT="${DATA_ROOT:-/data}"                # downloads + library, one filesystem
MEDIA_USER="${MEDIA_USER:-media}"              # account the containers run as
TZ_NAME="${TZ_NAME:-America/Indiana/Indianapolis}"
ADMIN_BIND="${ADMIN_BIND:-127.0.0.1}"          # where the *arr / SAB web UIs listen
DOMAIN="${DOMAIN:-example.com}"                # admin apps at DOMAIN/sonarr etc.
EMBY_HOST="${EMBY_HOST:-emby.$DOMAIN}"
PLEX_HOST="${PLEX_HOST:-plex.$DOMAIN}"
DASH_HOST="${DASH_HOST:-dash.$DOMAIN}"         # dashboard address
DASH_USER="${DASH_USER:-admin}"                # dashboard and VPN login name
VPN_HOST="${VPN_HOST:-vpn.$DOMAIN}"            # VPN address and management page
ENABLE_VPN="${ENABLE_VPN:-0}"                  # 1 = turn the VPN on

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
APPS=(sabnzbd prowlarr sonarr sonarr4k radarr radarr4k emby plex homepage wg-easy)
CATEGORIES=(tv tv4k movies movies4k)
PUID=""
PGID=""
NEW_DASH_PASSWORD=""
NEW_VPN_PASSWORD=""

log()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!! \033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mxx \033[0m %s\n' "$*" >&2; exit 1; }
trap 'die "Stopped at line $LINENO: $BASH_COMMAND"' ERR

# Nearest part of a path that already exists, so we can tell which
# filesystem a folder will land on before creating it.
existing_ancestor() {
  local p="$1"
  while [[ ! -e "$p" ]]; do p="$(dirname "$p")"; done
  printf '%s\n' "$p"
}
fstype_of()     { findmnt -n -o FSTYPE --target "$(existing_ancestor "$1")"; }
is_network_fs() { case "$1" in nfs|nfs4|cifs|smb3|fuse.sshfs|fuse.rclone|9p) return 0 ;; *) return 1 ;; esac; }

# Read and write single KEY=value lines in the stack's .env without touching
# anything else in it (ownership, permissions and other lines stay as they are).
env_get() { { sed -n "s/^$1=//p" "$STACK_DIR/.env" 2>/dev/null || true; } | head -n1; }
env_set() {
  local file="$STACK_DIR/.env" tmp
  if grep -q "^$1=" "$file"; then
    tmp="$(mktemp)"
    K="$1" V="$2" awk 'index($0, ENVIRON["K"] "=") == 1 { print ENVIRON["K"] "=" ENVIRON["V"]; next } { print }' "$file" > "$tmp"
    cat "$tmp" > "$file"
    rm -f "$tmp"
  else
    printf '%s=%s\n' "$1" "$2" >> "$file"
  fi
}

new_password() { openssl rand -base64 24 | tr -dc 'A-Za-z0-9' | cut -c1-20; }
vpn_on()       { [[ ",$(env_get COMPOSE_PROFILES)," == *",vpn,"* ]]; }

# Write a file from stdin only if it doesn't exist yet, so your edits survive re-runs.
write_if_missing() {
  if [[ -e "$1" ]]; then cat >/dev/null; else cat > "$1"; fi
}

preflight() {
  [[ $EUID -eq 0 ]] || die "Run this with sudo."
  [[ "${ID:-}" == ubuntu ]] || die "This script is for Ubuntu; found ${PRETTY_NAME:-an unknown OS}."

  local f
  for f in docker-compose.yml Caddyfile; do
    [[ -f "$SCRIPT_DIR/$f" ]] || die "$f must sit next to setup.sh."
  done

  if command -v snap >/dev/null 2>&1 && snap list docker >/dev/null 2>&1; then
    die "Docker is installed as a snap, which is confined and breaks mounts outside /home. Run 'sudo snap remove docker' and try again."
  fi

  local appdata_fs data_fs
  appdata_fs="$(fstype_of "$APPDATA")"
  data_fs="$(fstype_of "$DATA_ROOT")"
  if is_network_fs "$appdata_fs"; then
    die "$APPDATA is on $appdata_fs. The apps keep SQLite databases there, which lock up or corrupt on network storage. Point APPDATA at a local disk."
  fi
  if is_network_fs "$data_fs"; then
    warn "$DATA_ROOT is on $data_fs. That works, but SABnzbd will download and unpack over the network. Fine if the storage box is in the same datacenter."
  fi
  log "Ubuntu ${VERSION_ID:-?}: configs on $appdata_fs, media on $data_fs"
  if [[ "$DOMAIN" == example.com ]]; then
    warn "No DOMAIN given; using example.com as a placeholder. Set DOMAIN in $STACK_DIR/.env before going public."
  fi
}

tune_network() {
  local conf=/etc/sysctl.d/90-mediastack-net.conf
  if [[ -f $conf ]]; then
    log "Network tuning already in place"
    return 0
  fi
  log "Turning on BBR congestion control with the fq queue"
  modprobe tcp_bbr 2>/dev/null || true
  echo tcp_bbr > /etc/modules-load.d/bbr.conf
  cat > "$conf" <<'EOF'
# Written by mediastack setup.sh. BBR with fq holds throughput far better than
# the default (CUBIC) on long, high-bandwidth paths such as streaming overseas.
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
EOF
  sysctl --system >/dev/null
}

install_docker() {
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    log "Docker already installed ($(docker --version))"
    return 0
  fi
  log "Installing Docker Engine from Docker's own apt repository"
  export DEBIAN_FRONTEND=noninteractive

  # Ubuntu's own docker.io packages conflict with Docker's; remove any present.
  local old=() p
  for p in docker.io docker-doc docker-compose docker-compose-v2 podman-docker containerd runc; do
    if dpkg -s "$p" >/dev/null 2>&1; then old+=("$p"); fi
  done
  if ((${#old[@]})); then apt-get remove -y -qq "${old[@]}"; fi

  apt-get update -qq
  apt-get install -y -qq ca-certificates curl
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc

  # Docker's repo can lag a brand-new Ubuntu release by a few weeks.
  local codename="${UBUNTU_CODENAME:-${VERSION_CODENAME:-}}"
  if ! curl -fsI "https://download.docker.com/linux/ubuntu/dists/${codename}/Release" >/dev/null 2>&1; then
    warn "Docker has no repository for '${codename}' yet; using the 24.04 (noble) packages"
    codename=noble
  fi
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu ${codename} stable" \
    > /etc/apt/sources.list.d/docker.list

  apt-get update -qq
  apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  systemctl enable --now docker >/dev/null
}

configure_docker() {
  local cfg=/etc/docker/daemon.json
  if [[ -f $cfg ]]; then
    log "Leaving the existing $cfg alone (make sure it limits log size)"
    return 0
  fi
  log "Capping each container's logs at 3 x 10 MB"
  install -d /etc/docker
  cat > "$cfg" <<'EOF'
{
  "log-driver": "json-file",
  "log-opts": { "max-size": "10m", "max-file": "3" }
}
EOF
  systemctl restart docker
}

create_user() {
  if ! getent group "$MEDIA_USER" >/dev/null; then
    groupadd --system "$MEDIA_USER"
  fi
  if ! id -u "$MEDIA_USER" >/dev/null 2>&1; then
    useradd --system --gid "$MEDIA_USER" --no-create-home --home-dir /nonexistent \
      --shell /usr/sbin/nologin "$MEDIA_USER"
  fi
  PUID="$(id -u "$MEDIA_USER")"
  PGID="$(getent group "$MEDIA_USER" | cut -d: -f3)"
  log "Apps will run as $MEDIA_USER ($PUID:$PGID)"

  if [[ -n "${SUDO_USER:-}" && "$SUDO_USER" != root ]]; then
    usermod -aG "$MEDIA_USER,docker" "$SUDO_USER"
    log "Added $SUDO_USER to the $MEDIA_USER and docker groups (takes effect at next login)"
  fi
}

make_dirs() {
  log "Creating the folder layout under $DATA_ROOT and $APPDATA"
  local c dirs=(
    "$DATA_ROOT" "$DATA_ROOT/usenet" "$DATA_ROOT/usenet/incomplete"
    "$DATA_ROOT/usenet/complete" "$DATA_ROOT/media"
  )
  for c in "${CATEGORIES[@]}"; do
    dirs+=("$DATA_ROOT/usenet/complete/$c" "$DATA_ROOT/media/$c")
  done
  mkdir -p "${dirs[@]}"

  # Only the folders themselves: anything already inside them is left alone.
  # 2775 = group-writable, and new files inherit the media group (setgid).
  if ! chown "$PUID:$PGID" "${dirs[@]}" || ! chmod 2775 "${dirs[@]}"; then
    warn "Couldn't set ownership under $DATA_ROOT (root-squashed NFS?). UID $PUID must be able to write there."
  fi

  local a
  for a in "${APPS[@]}"; do
    mkdir -p "$APPDATA/$a"
    chown "$PUID:$PGID" "$APPDATA/$a"
  done
  mkdir -p "$APPDATA/caddy/data" "$APPDATA/caddy/config"
}

# Fresh installs only. Gives each *arr its path (so example.com/sonarr works)
# and makes it always require a login. Behind Caddy every request looks like it
# comes from the local network, so "Disabled for Local Addresses" would let
# anyone on the internet straight in. The apps fill in every other setting.
preseed_arrs() {
  local app cfg
  for app in sonarr sonarr4k radarr radarr4k prowlarr; do
    cfg="$APPDATA/$app/config.xml"
    if [[ -e $cfg ]]; then continue; fi
    cat > "$cfg" <<EOF
<Config>
  <UrlBase>/$app</UrlBase>
  <AuthenticationRequired>Enabled</AuthenticationRequired>
</Config>
EOF
    chown "$PUID:$PGID" "$cfg"
  done
  log "Gave each *arr its URL path and made logins mandatory"
}

mount_order() {
  local mnt
  mnt="$(findmnt -n -o TARGET --target "$DATA_ROOT")"
  if [[ "$mnt" == / ]]; then
    return 0
  fi
  log "$DATA_ROOT is on the $mnt mount; Docker will wait for it at boot"
  install -d /etc/systemd/system/docker.service.d
  cat > /etc/systemd/system/docker.service.d/10-wait-for-media.conf <<EOF
# Written by mediastack setup.sh. Without this, Docker can start before the
# media mount is up, and Emby, Sonarr and Radarr see an empty library.
[Unit]
RequiresMountsFor=$mnt
EOF
  systemctl daemon-reload
}

write_stack() {
  log "Writing the stack to $STACK_DIR"
  install -d -m 0755 "$STACK_DIR"

  local f
  if [[ ! "$SCRIPT_DIR" -ef "$STACK_DIR" ]]; then
    for f in docker-compose.yml Caddyfile; do
      if [[ -f "$STACK_DIR/$f" ]] && ! cmp -s "$SCRIPT_DIR/$f" "$STACK_DIR/$f"; then
        cp -p "$STACK_DIR/$f" "$STACK_DIR/$f.bak.$(date +%Y%m%d-%H%M%S)"
        warn "$STACK_DIR/$f had changes; saved a .bak copy before replacing it"
      fi
      install -m 0644 "$SCRIPT_DIR/$f" "$STACK_DIR/$f"
    done
    if [[ -f "$SCRIPT_DIR/README.md" ]]; then
      install -m 0644 "$SCRIPT_DIR/README.md" "$STACK_DIR/README.md"
    fi
    # Keep a copy of the scripts with the stack, so "stack" can run setup later.
    install -m 0755 "$SCRIPT_DIR/setup.sh" "$STACK_DIR/setup.sh"
    if [[ -f "$SCRIPT_DIR/stack" ]]; then
      install -m 0755 "$SCRIPT_DIR/stack" "$STACK_DIR/stack"
    fi
  fi
  if [[ -x "$STACK_DIR/stack" ]]; then
    ln -sf "$STACK_DIR/stack" /usr/local/bin/stack
  fi

  # Per-app Caddy addresses written by "stack install". The comment-only file
  # keeps the Caddyfile's import valid while no apps are installed.
  install -d -m 0755 "$STACK_DIR/caddy-apps"
  write_if_missing "$STACK_DIR/caddy-apps/_about.caddy" <<'EOF'
# Each app installed with the "stack" command gets its own file here, loaded by
# the Caddyfile. "stack remove <app>" deletes it. Don't edit by hand.
EOF
  # What answers at the root of the domain. "stack install aurora" replaces
  # this with Aurora; "stack remove aurora" puts the redirect back.
  write_if_missing "$STACK_DIR/caddy-apps/root.conf" <<'EOF'
# Root of the domain: Aurora isn't installed, so send visitors to Emby.
redir https://{$EMBY_HOST}
EOF

  if [[ -f "$STACK_DIR/.env" ]]; then
    log "Keeping the existing $STACK_DIR/.env"
    return 0
  fi
  cat > "$STACK_DIR/.env" <<EOF
# Written by setup.sh on $(date +%F). After editing, run: docker compose up -d

# Optional pieces to run, comma-separated: proxy, plex
# Leave empty until DNS points here; set to "proxy" to go public.
COMPOSE_PROFILES=

# Account the apps run as. It must own DATA_ROOT and APPDATA.
PUID=$PUID
PGID=$PGID
STACK_TZ=$TZ_NAME

# Where things live on the host
APPDATA=$APPDATA
DATA_ROOT=$DATA_ROOT

# Where the *arr, Prowlarr and SABnzbd web UIs listen. 127.0.0.1 means SSH tunnel
# only. A WireGuard address works too, but that interface must be up before Docker.
ADMIN_BIND=$ADMIN_BIND

# Public addresses, used by Caddy with the proxy profile. Each needs a DNS record
# pointing at this server. Admin apps live at https://DOMAIN/sonarr and so on;
# Aurora takes the root of DOMAIN once AURORA_PORT is set (see Caddyfile).
DOMAIN=$DOMAIN
EMBY_HOST=$EMBY_HOST
PLEX_HOST=$PLEX_HOST
AURORA_PORT=

# Plex claim token from https://plex.tv/claim (expires 4 minutes after you make it)
PLEX_CLAIM=

# Dashboard (Homepage) address and login. setup.sh creates the password and
# saves it in dashboard-login.txt next to this file; only its hash lives here.
DASH_HOST=$DASH_HOST
DASH_USER=$DASH_USER

# VPN (wg-easy): the address devices connect to, also its management page.
# Turn the VPN on by adding "vpn" to COMPOSE_PROFILES (or ENABLE_VPN=1 setup.sh).
VPN_HOST=$VPN_HOST

# API keys the dashboard uses to read each app. setup.sh copies them from the
# apps' own settings; re-run it if you ever regenerate a key. Emby's you create
# yourself in Emby (Settings > Advanced > API Keys).
EMBY_API_KEY=
EOF
  # Readable by the docker group so 'docker compose' works without sudo.
  chown root:docker "$STACK_DIR/.env"
  chmod 640 "$STACK_DIR/.env"
}

# The dashboard login. Homepage has none of its own, so Caddy asks for this one.
# Created once; delete DASH_PASS_HASH from .env and re-run to get a new password.
dashboard_login() {
  if [[ -n "$(env_get DASH_PASS_HASH)" ]]; then
    log "Dashboard login already set"
    return 0
  fi
  log "Creating a login for the dashboard at $DASH_HOST"
  local pw hash
  pw="$(new_password)"
  hash="$(docker run --rm caddy:2 caddy hash-password --plaintext "$pw")"
  if ! grep -q '^DASH_HOST=' "$STACK_DIR/.env"; then
    printf '\n# Dashboard (Homepage) login; the password is in dashboard-login.txt\n' >> "$STACK_DIR/.env"
  fi
  if [[ -z "$(env_get DASH_HOST)" ]]; then env_set DASH_HOST "$DASH_HOST"; fi
  if [[ -z "$(env_get DASH_USER)" ]]; then env_set DASH_USER "$DASH_USER"; fi
  env_set DASH_PASS_HASH "'$hash'"     # single quotes: the hash contains $ signs
  printf 'Dashboard: https://%s\nUser:      %s\nPassword:  %s\n' \
    "$(env_get DASH_HOST)" "$(env_get DASH_USER)" "$pw" > "$STACK_DIR/dashboard-login.txt"
  chmod 600 "$STACK_DIR/dashboard-login.txt"
  NEW_DASH_PASSWORD="$pw"
}

# VPN (wg-easy), before the stack starts. Makes sure VPN_HOST is in .env (the
# Caddyfile needs it), turns the VPN on if ENABLE_VPN=1, and on the very first
# start hands wg-easy a one-time file with its admin login and the address
# devices connect to. That way its setup page is never left open for a
# stranger to claim.
vpn_prepare() {
  if [[ -z "$(env_get VPN_HOST)" ]]; then
    printf '\n# VPN (wg-easy) address and management page\n' >> "$STACK_DIR/.env"
    env_set VPN_HOST "$VPN_HOST"
  fi
  if [[ "$ENABLE_VPN" == 1 ]] && ! vpn_on; then
    local p
    p="$(env_get COMPOSE_PROFILES)"
    env_set COMPOSE_PROFILES "${p:+$p,}vpn"
    log "Turned on the VPN"
  fi
  if ! vpn_on; then
    return 0
  fi

  modprobe wireguard 2>/dev/null || true
  echo wireguard > /etc/modules-load.d/wireguard.conf

  if compgen -G "$APPDATA/wg-easy/*" >/dev/null; then
    log "VPN already set up"
    return 0
  fi
  local pw user host init="$STACK_DIR/wg-easy-init.env"
  pw="$(new_password)"
  user="$(env_get DASH_USER)"
  user="${user:-$DASH_USER}"
  host="$(env_get VPN_HOST)"
  install -m 600 /dev/null "$init"
  cat > "$init" <<EOF
# One-time setup for wg-easy's first start. setup.sh deletes this afterwards.
INIT_ENABLED=true
INIT_USERNAME=$user
INIT_PASSWORD=$pw
INIT_HOST=$host
INIT_PORT=51820
INIT_DNS=1.1.1.1,1.0.0.1
EOF
  install -m 600 /dev/null "$STACK_DIR/vpn-login.txt"
  printf 'VPN page: https://%s\nUser:     %s\nPassword: %s\n' "$host" "$user" "$pw" > "$STACK_DIR/vpn-login.txt"
  NEW_VPN_PASSWORD="$pw"
  log "Prepared the VPN's admin login"
}

# After the stack starts: once wg-easy has finished its first-start setup,
# delete the one-time file and recreate the container without it, so the
# password doesn't linger in the container's settings.
vpn_finish() {
  local init="$STACK_DIR/wg-easy-init.env" i
  if [[ ! -e "$init" ]]; then
    return 0
  fi
  for ((i = 0; i < 60; i++)); do
    if [[ -e "$APPDATA/wg-easy/wg0.conf" ]]; then break; fi
    sleep 2
  done
  if [[ ! -e "$APPDATA/wg-easy/wg0.conf" ]]; then
    warn "The VPN hasn't finished setting up. Check: docker compose logs wg-easy. Then re-run setup.sh."
    return 0
  fi
  sleep 10    # let the first start finish writing before the container is recreated
  rm -f "$init"
  docker compose up -d wg-easy >/dev/null 2>&1
  log "VPN is set up; removed its one-time setup file"
}

# Homepage's config: one card per app. Written only if missing, so your
# edits in $APPDATA/homepage survive re-runs.
homepage_config() {
  local dir="$APPDATA/homepage"
  mkdir -p "$dir"

  write_if_missing "$dir/settings.yaml" <<'EOF'
title: Aurora Pro
theme: dark
color: slate
headerStyle: clean
EOF

  write_if_missing "$dir/docker.yaml" <<'EOF'
# Container status comes from the socket proxy in the stack (read-only).
local:
  host: socket-proxy
  port: 2375
EOF

  write_if_missing "$dir/widgets.yaml" <<'EOF'
- resources:
    label: Server
    cpu: true
    memory: true
- resources:
    label: Media array
    disk: /data
- resources:
    label: System disk
    disk: /
EOF

  write_if_missing "$dir/bookmarks.yaml" <<'EOF'
[]
EOF

  write_if_missing "$dir/services.yaml" <<'EOF'
# One card per app. The status dot and CPU/memory come from Docker; the
# Version line and activity come from each app's own API.
# {{HOMEPAGE_VAR_...}} values come from /opt/mediastack/.env (setup.sh fills
# them in). Edit freely; changes show on the next page refresh.

- Downloads:
    - SABnzbd:
        icon: sabnzbd.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/sabnzbd
        server: local
        container: sabnzbd
        showStats: true
        widgets:
          - type: customapi
            url: http://sabnzbd:8080/sabnzbd/api?mode=version&output=json&apikey={{HOMEPAGE_VAR_SABNZBD_KEY}}
            mappings:
              - field: version
                label: Version
          - type: sabnzbd
            url: http://sabnzbd:8080/sabnzbd
            key: "{{HOMEPAGE_VAR_SABNZBD_KEY}}"

    - Prowlarr:
        icon: prowlarr.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/prowlarr
        server: local
        container: prowlarr
        showStats: true
        widgets:
          - type: customapi
            url: http://prowlarr:9696/prowlarr/api/v1/system/status
            headers:
              X-Api-Key: "{{HOMEPAGE_VAR_PROWLARR_KEY}}"
            mappings:
              - field: version
                label: Version
          - type: prowlarr
            url: http://prowlarr:9696/prowlarr
            key: "{{HOMEPAGE_VAR_PROWLARR_KEY}}"

- TV:
    - Sonarr:
        icon: sonarr.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/sonarr
        server: local
        container: sonarr
        showStats: true
        widgets:
          - type: customapi
            url: http://sonarr:8989/sonarr/api/v3/system/status
            headers:
              X-Api-Key: "{{HOMEPAGE_VAR_SONARR_KEY}}"
            mappings:
              - field: version
                label: Version
          - type: sonarr
            url: http://sonarr:8989/sonarr
            key: "{{HOMEPAGE_VAR_SONARR_KEY}}"

    - Sonarr 4K:
        icon: sonarr.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/sonarr4k
        server: local
        container: sonarr4k
        showStats: true
        widgets:
          - type: customapi
            url: http://sonarr4k:8989/sonarr4k/api/v3/system/status
            headers:
              X-Api-Key: "{{HOMEPAGE_VAR_SONARR4K_KEY}}"
            mappings:
              - field: version
                label: Version
          - type: sonarr
            url: http://sonarr4k:8989/sonarr4k
            key: "{{HOMEPAGE_VAR_SONARR4K_KEY}}"

- Movies:
    - Radarr:
        icon: radarr.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/radarr
        server: local
        container: radarr
        showStats: true
        widgets:
          - type: customapi
            url: http://radarr:7878/radarr/api/v3/system/status
            headers:
              X-Api-Key: "{{HOMEPAGE_VAR_RADARR_KEY}}"
            mappings:
              - field: version
                label: Version
          - type: radarr
            url: http://radarr:7878/radarr
            key: "{{HOMEPAGE_VAR_RADARR_KEY}}"

    - Radarr 4K:
        icon: radarr.png
        href: https://{{HOMEPAGE_VAR_DOMAIN}}/radarr4k
        server: local
        container: radarr4k
        showStats: true
        widgets:
          - type: customapi
            url: http://radarr4k:7878/radarr4k/api/v3/system/status
            headers:
              X-Api-Key: "{{HOMEPAGE_VAR_RADARR4K_KEY}}"
            mappings:
              - field: version
                label: Version
          - type: radarr
            url: http://radarr4k:7878/radarr4k
            key: "{{HOMEPAGE_VAR_RADARR4K_KEY}}"

- Streaming:
    - Emby:
        icon: emby.png
        href: https://{{HOMEPAGE_VAR_EMBY_HOST}}
        server: local
        container: emby
        showStats: true
        widgets:
          - type: customapi
            url: http://emby:8096/System/Info/Public
            mappings:
              - field: Version
                label: Version
              - field: ServerName
                label: Server
          # Now playing: create an API key in Emby (Settings > Advanced >
          # API Keys), set EMBY_API_KEY in /opt/mediastack/.env, run
          # "docker compose up -d", then uncomment these four lines:
          # - type: emby
          #   url: http://emby:8096
          #   key: "{{HOMEPAGE_VAR_EMBY_KEY}}"
          #   enableMediaControl: false

- Server:
    - Caddy:
        icon: caddy.png
        description: HTTPS and routing for every address
        server: local
        container: caddy
        showStats: true
    # VPN (wg-easy). Uncomment if the VPN is turned on.
    # - WireGuard VPN:
    #     icon: wireguard.png
    #     href: https://{{HOMEPAGE_VAR_VPN_HOST}}
    #     description: Devices and QR codes
    #     server: local
    #     container: wg-easy
    #     showStats: true
    # Aurora runs natively, outside Docker, so it gets a reachability check
    # instead of a container status. Uncomment once it's serving the domain.
    # - Aurora:
    #     href: https://{{HOMEPAGE_VAR_DOMAIN}}
    #     siteMonitor: https://{{HOMEPAGE_VAR_DOMAIN}}
EOF

  chown -R "$PUID:$PGID" "$dir"
}

# Copy each app's API key into .env so the dashboard can read it. The keys
# only exist once each app has started at least once.
homepage_keys() {
  local app key var i
  for app in sonarr sonarr4k radarr radarr4k prowlarr; do
    key=""
    for ((i = 0; i < 30; i++)); do
      key="$({ sed -n 's|.*<ApiKey>\([^<]*\)</ApiKey>.*|\1|p' "$APPDATA/$app/config.xml" 2>/dev/null || true; } | head -n1)"
      if [[ -n "$key" ]]; then break; fi
      sleep 2
    done
    var="$(printf '%s' "$app" | tr '[:lower:]' '[:upper:]')_API_KEY"
    if [[ -n "$key" ]]; then
      env_set "$var" "$key"
    else
      warn "No API key found for $app yet; its dashboard card will show an error until you re-run setup.sh"
    fi
  done
  key="$({ sed -n 's/^api_key = //p' "$APPDATA/sabnzbd/sabnzbd.ini" 2>/dev/null || true; } | head -n1)"
  if [[ -n "$key" ]]; then env_set SABNZBD_API_KEY "$key"; fi
  if ! grep -q '^EMBY_API_KEY=' "$STACK_DIR/.env"; then env_set EMBY_API_KEY ""; fi

  log "Gave the dashboard each app's API key"
  docker compose up -d homepage >/dev/null
}

gpu_override() {
  local out="$STACK_DIR/docker-compose.override.yml"
  if [[ -e $out ]]; then
    log "Keeping the existing $(basename "$out")"
    return 0
  fi

  if command -v nvidia-ctk >/dev/null 2>&1; then
    log "NVIDIA Container Toolkit found; giving Emby and Plex the GPU"
    cat > "$out" <<'EOF'
# Written by setup.sh: NVIDIA GPU for hardware transcoding (NVENC/NVDEC).
x-nvidia: &nvidia
  deploy:
    resources:
      reservations:
        devices:
          - driver: nvidia
            count: all
            capabilities: [gpu]

services:
  emby:
    <<: *nvidia
    environment:
      NVIDIA_DRIVER_CAPABILITIES: all
  plex:
    <<: *nvidia
    environment:
      NVIDIA_DRIVER_CAPABILITIES: all
EOF
  elif command -v nvidia-smi >/dev/null 2>&1; then
    warn "NVIDIA GPU found, but the NVIDIA Container Toolkit isn't installed. Install it, then re-run this script to hand the GPU to Emby."
  elif compgen -G '/dev/dri/renderD*' >/dev/null; then
    # A render node means a GPU that can actually encode. Server management
    # chips (ASPEED, Matrox) create /dev/dri too, but without one.
    log "Found a GPU render node; giving Emby and Plex the GPU (Intel QSV / VAAPI)"
    cat > "$out" <<'EOF'
# Written by setup.sh: /dev/dri exists, so Emby and Plex get the GPU
# for hardware transcoding (Intel Quick Sync, or VAAPI on Intel/AMD).
services:
  emby:
    devices: ["/dev/dri:/dev/dri"]
  plex:
    devices: ["/dev/dri:/dev/dri"]
EOF
  else
    log "No GPU found; Emby will transcode on the CPU"
  fi
}

start_stack() {
  log "Pulling images and starting the stack (the first pull takes a few minutes)"
  docker compose pull --quiet
  check_caddyfile
  docker compose up -d
  # Caddy only reads its Caddyfile when its container starts, and replacing the
  # file doesn't reach a container that's already running. Recreate it so the
  # current Caddyfile is the one in use.
  if docker compose ps --status running --services 2>/dev/null | grep -qx caddy; then
    docker compose up -d --force-recreate --no-deps caddy >/dev/null 2>&1
    log "Restarted Caddy with the current Caddyfile"
  fi
}

# A broken Caddyfile would take every site down, so check it before anything
# restarts. Only matters once the proxy is turned on.
check_caddyfile() {
  if [[ ",$(env_get COMPOSE_PROFILES)," != *",proxy,"* ]]; then
    return 0
  fi
  if ! docker compose run --rm --no-deps -T caddy \
      caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
    die "The Caddyfile in $STACK_DIR doesn't validate, so nothing was restarted. See why with: cd $STACK_DIR && docker compose run --rm caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile"
  fi
}

# Two SABnzbd settings the stack depends on:
#  - url_base = /sabnzbd, so https://DOMAIN/sabnzbd reaches it. Without it SAB
#    serves from the root of its port and Caddy's path never matches.
#  - host_whitelist must include "sabnzbd" (the *arrs call http://sabnzbd:8080)
#    and DOMAIN, or SAB answers "Hostname verification failed".
sab_settings() {
  local ini="$APPDATA/sabnzbd/sabnzbd.ini" i current new name base
  for ((i = 0; i < 60; i++)); do
    if grep -q '^host_whitelist' "$ini" 2>/dev/null; then break; fi
    sleep 2
  done
  if ! grep -q '^host_whitelist' "$ini" 2>/dev/null; then
    warn "SABnzbd hasn't written its config yet. Under Config > Special, set url_base to /sabnzbd and add sabnzbd and $DOMAIN to host_whitelist."
    return 0
  fi

  current="$(sed -n 's/^host_whitelist = //p' "$ini" | head -n1)"
  new="$current"
  for name in sabnzbd "$DOMAIN"; do
    if [[ ",${new// /}," != *",$name,"* ]]; then
      new="$name${new:+, $new}"
    fi
  done
  base="$(sed -n 's/^url_base = //p' "$ini" | head -n1)"

  if [[ "$new" == "$current" && "$base" == /sabnzbd ]]; then
    log "SABnzbd already lives at /sabnzbd and accepts sabnzbd and $DOMAIN"
    return 0
  fi
  log "Putting SABnzbd at /sabnzbd and letting it answer to sabnzbd and $DOMAIN"
  docker compose stop sabnzbd >/dev/null
  sed -i "s|^host_whitelist = .*|host_whitelist = ${new}|" "$ini"
  if grep -q '^url_base' "$ini"; then
    sed -i 's|^url_base = .*|url_base = /sabnzbd|' "$ini"
  else
    sed -i '/^\[misc\]/a url_base = /sabnzbd' "$ini"
  fi
  docker compose start sabnzbd >/dev/null
}

summary() {
  local ip a="$ADMIN_BIND" listen="$ADMIN_BIND and 127.0.0.1" who="${SUDO_USER:-${USER:-root}}"
  local dash status
  ip="$(hostname -I | awk '{print $1}')"
  dash="$(env_get DASH_HOST)"
  if [[ "$a" == 127.0.0.1 ]]; then listen="127.0.0.1"; fi
  if [[ ",$(env_get COMPOSE_PROFILES)," == *",proxy,"* ]]; then
    status="Stack is running, and Caddy is serving it on your domain."
  else
    status="Stack is running. Nothing is public yet: the web UIs listen on $listen only."
  fi
  cat <<EOF

$status

Dashboard: https://$dash  (or http://localhost:3000 through the tunnel)
  Login is in $STACK_DIR/dashboard-login.txt
EOF
  if [[ -n "$NEW_DASH_PASSWORD" ]]; then
    printf '  New login:  user %s, password %s\n' "$(env_get DASH_USER)" "$NEW_DASH_PASSWORD"
  fi
  if vpn_on; then
    printf '\nVPN: add devices at https://%s\n  Login is in %s/vpn-login.txt\n' "$(env_get VPN_HOST)" "$STACK_DIR"
    if [[ -n "$NEW_VPN_PASSWORD" ]]; then
      printf '  New login:  user %s, password %s\n' "$(env_get DASH_USER)" "$NEW_VPN_PASSWORD"
    fi
  fi
  cat <<EOF

Set up logins now, before you turn on the domain:
  - SABnzbd has no login by default. Set a username and password under
    Config > General, or anyone who finds https://$DOMAIN/sabnzbd can use
    your Usenet account. Then, on that same page, set External internet
    access to Full Web interface, or the domain gets "access denied".
  - Each *arr asks you to create a login on first visit. Leave "Authentication
    Required" on Enabled. "Disabled for Local Addresses" turns the login off
    for everyone once Caddy is in front.

Until then, reach them from your own computer through an SSH tunnel:
  ssh -N -L 8080:$a:8080 -L 9696:$a:9696 -L 8989:$a:8989 -L 8990:$a:8990 \\
      -L 7878:$a:7878 -L 7879:$a:7879 -L 8096:127.0.0.1:8096 -L 3000:127.0.0.1:3000 $who@$ip
then browse to http://localhost:8989/sonarr, http://localhost:8080/sabnzbd,
http://localhost:8096 and so on.

Once the domain is on (README: "Your domain and certificates"):
  https://$DOMAIN/sonarr   /sonarr4k   /radarr   /radarr4k   /prowlarr   /sabnzbd
  https://$EMBY_HOST
  https://$dash

Inside the apps, connect to each other by name, never localhost:
  SABnzbd   host sabnzbd, port 8080, URL base /sabnzbd
  Prowlarr  http://prowlarr:9696/prowlarr
  Sonarr    http://sonarr:8989/sonarr     Sonarr 4K  http://sonarr4k:8989/sonarr4k
  Radarr    http://radarr:7878/radarr     Radarr 4K  http://radarr4k:7878/radarr4k

Folders (the same inside every container):
  SABnzbd temp      /data/usenet/incomplete
  SABnzbd complete  /data/usenet/complete   categories: tv, tv4k, movies, movies4k
  Root folders      /data/media/tv  /data/media/tv4k  /data/media/movies  /data/media/movies4k

Next: $STACK_DIR/README.md covers wiring the apps together and going public.
Add or remove apps, and update everything, with the stack command:
  stack list    stack install plex    stack update
EOF
}

main() {
  # shellcheck source=/dev/null
  . /etc/os-release
  preflight
  tune_network
  install_docker
  configure_docker
  create_user
  make_dirs
  preseed_arrs
  mount_order
  write_stack
  homepage_config
  dashboard_login      # before start: Caddy needs the login to load its config
  vpn_prepare          # before start: Caddy needs VPN_HOST, wg-easy its first-start login
  gpu_override
  cd "$STACK_DIR"
  start_stack
  sab_settings
  homepage_keys
  vpn_finish
  summary
}

main "$@"
