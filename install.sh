#!/usr/bin/env bash
# Installe Speed Test IPv6 sur un hôte Proxmox VE.
# Par défaut dans un conteneur LXC dédié ; avec --host, directement sur la machine.
set -euo pipefail

REPO="${REPO:-Elronne2/speedtest-ipv6}"
BRANCH="${BRANCH:-main}"
APP=speedtest6

ACTION=install
CTID="" STORAGE="" TMPL_STORAGE="" BRIDGE=vmbr0 VLAN="" PORT=8606
IP4="" GW4="" IP6=auto GW6="" CT_HOSTNAME=speedtest-ipv6 ALLOW4=0 NOWAN=0 BINARY=""

info() { printf '\033[36m•\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m✓\033[0m %s\n' "$*"; }
die()  { printf '\033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Utilisation : install.sh [action] [options]

Actions
  (aucune)              crée un conteneur LXC et y installe le speed test
  --host                installe directement sur cette machine, sans conteneur
  --into CTID           installe dans un conteneur Debian ou Ubuntu existant
  --update CTID         met à jour le speed test dans ce conteneur
  --update-host         met à jour l'installation faite avec --host
  --uninstall-host      retire l'installation faite avec --host

Options
  --port N              port de la page web (8606)
  --allow-ipv4          autorise aussi les tests lancés en IPv4
  --no-wan              désactive le test du serveur vers Internet
  --binary FICHIER      installe ce binaire au lieu de le télécharger depuis GitHub
Options du conteneur
  --ctid N              numéro (le prochain libre)
  --hostname NOM        nom (speedtest-ipv6)
  --storage NOM         stockage du disque (détecté)
  --template-storage N  stockage du modèle Debian (détecté)
  --bridge NOM          pont réseau (vmbr0)
  --vlan N              VLAN
  --ip6 VALEUR          auto, dhcp ou adresse/préfixe (auto)
  --gw6 ADRESSE         passerelle IPv6, avec une adresse fixe
  --ip4 VALEUR          dhcp, none ou adresse/préfixe (dhcp, ou none si l'hôte n'a pas d'IPv4)
  --gw4 ADRESSE         passerelle IPv4, avec une adresse fixe
EOF
}

is_num() { [[ "$1" =~ ^[0-9]+$ ]]; }

while (($#)); do
  case "$1" in
    --host) ACTION=host ;;
    --update-host) ACTION=update-host ;;
    --uninstall-host) ACTION=uninstall-host ;;
    --allow-ipv4) ALLOW4=1 ;;
    --no-wan) NOWAN=1 ;;
    -h|--help) usage; exit 0 ;;
    --binary|--into|--update|--port|--ctid|--hostname|--storage|--template-storage|--bridge|--vlan|--ip4|--gw4|--ip6|--gw6)
      [[ $# -ge 2 ]] || die "$1 attend une valeur"
      case "$1" in
        --into) ACTION=into; CTID=$2 ;;
        --update) ACTION=update; CTID=$2 ;;
        --binary) BINARY=$2 ;;
        --port) PORT=$2 ;;
        --ctid) CTID=$2 ;;
        --hostname) CT_HOSTNAME=$2 ;;
        --storage) STORAGE=$2 ;;
        --template-storage) TMPL_STORAGE=$2 ;;
        --bridge) BRIDGE=$2 ;;
        --vlan) VLAN=$2 ;;
        --ip4) IP4=$2 ;;
        --gw4) GW4=$2 ;;
        --ip6) IP6=$2 ;;
        --gw6) GW6=$2 ;;
      esac
      shift ;;
    *) usage >&2; die "option inconnue : $1" ;;
  esac
  shift
done

is_num "$PORT" && ((PORT >= 1 && PORT <= 65535)) || die "port invalide : $PORT"
[[ -z $CTID ]] || is_num "$CTID" || die "numéro de conteneur invalide : $CTID"
[[ -z $VLAN ]] || is_num "$VLAN" || die "VLAN invalide : $VLAN"
[[ -z $BINARY || -f $BINARY ]] || die "fichier introuvable : $BINARY"
[[ $EUID -eq 0 ]] || die "à lancer en root"

WORK=$(mktemp -d)
CREATED=""
cleanup() {
  local code=$?
  rm -rf "$WORK"
  if ((code)) && [[ -n $CREATED ]]; then
    printf "\n\033[33mLe conteneur %s a été créé mais l'installation n'est pas finie.\n" "$CREATED" >&2
    printf 'Pour le supprimer : pct stop %s; pct destroy %s\033[0m\n' "$CREATED" "$CREATED" >&2
  fi
}
trap cleanup EXIT

fetch() { curl -fsSL --retry 3 --connect-timeout 10 -o "$2" "$1"; }

# Récupère le binaire publié et vérifie son empreinte. Échoue sans bruit s'il n'y en a pas.
get_binary() {
  local arch base file
  if [[ -n $BINARY ]]; then
    install -m 755 "$BINARY" "$WORK/$APP"
    return
  fi
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64) arch=arm64 ;;
    *) die "architecture non prise en charge : $(uname -m)" ;;
  esac
  file="$APP-linux-$arch"
  # raw.githubusercontent.com répond en IPv6, contrairement à github.com et à ses releases.
  base="https://raw.githubusercontent.com/$REPO/bin"
  fetch "$base/$file.gz" "$WORK/$file.gz" 2>/dev/null && fetch "$base/SHA256SUMS" "$WORK/SHA256SUMS" 2>/dev/null || return 1
  gunzip "$WORK/$file.gz"
  (cd "$WORK" && grep " $file\$" SHA256SUMS | sha256sum -c --quiet -) || die "empreinte du binaire incorrecte"
  mv "$WORK/$file" "$WORK/$APP"
  chmod 755 "$WORK/$APP"
}

get_source() {
  info "Pas de binaire publié : compilation depuis les sources"
  fetch "https://codeload.github.com/$REPO/tar.gz/refs/heads/$BRANCH" "$WORK/src.tar.gz" \
    || die "téléchargement impossible depuis GitHub (vérifie la connexion et le DNS de cette machine)"
}

# shellcheck disable=SC2016
# Compile dans le dossier de $1/src.tar.gz, puis retire le compilateur s'il n'était pas déjà là.
BUILD_SCRIPT='set -e
export DEBIAN_FRONTEND=noninteractive HOME=/root
had=1; command -v go >/dev/null || had=0
if [ $had = 0 ]; then apt-get update -qq; apt-get install -y -qq --no-install-recommends golang-go ca-certificates >/dev/null; fi
cd "$1"; mkdir -p src; tar xzf src.tar.gz -C src --strip-components=1; cd src
CGO_ENABLED=0 GOCACHE="$1/cache" GOTOOLCHAIN=local go build -trimpath -ldflags "-s -w -X main.version=$(cat VERSION)" -o ../speedtest6 .
if [ $had = 0 ]; then apt-get purge -y -qq --autoremove golang-go >/dev/null; apt-get clean; fi'

write_unit() {
  local opts="-listen :$PORT"
  ((ALLOW4)) && opts+=" -allow-ipv4"
  ((NOWAN)) && opts+=" -no-wan"
  cat >"$WORK/$APP.service" <<EOF
[Unit]
Description=Speed Test IPv6
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/$APP serve $opts
User=$APP
Restart=on-failure
RestartSec=3
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
}

USER_CMD="id $APP >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin $APP"

# ---------- Installation directe ----------
host_binary() {
  if ! get_binary; then
    get_source
    bash -c "$BUILD_SCRIPT" build "$WORK"
  fi
  install -m 755 "$WORK/$APP" "/usr/local/bin/$APP"
}

host_addresses() { ip -6 -o addr show scope global 2>/dev/null | awk '!/deprecated/ {sub("/.*","",$4); print $4}'; }

# ---------- Conteneur ----------
pick_storage() { # $1 = type de contenu, $2 = message
  local s
  s=$(pvesm status --content "$1" 2>/dev/null | awk 'NR>1 && $3=="active" {print $1, $6}' | sort -k2,2nr | awk 'NR==1 {print $1}')
  [[ -n $s ]] || die "$2"
  printf '%s' "$s"
}

in_ct() { pct exec "$CTID" -- bash -c "$1"; }

ct_binary() {
  if get_binary; then
    in_ct "systemctl stop $APP 2>/dev/null || true"
    pct push "$CTID" "$WORK/$APP" "/usr/local/bin/$APP" --perms 755
    return
  fi
  get_source
  in_ct "rm -rf /opt/build && mkdir -p /opt/build"
  pct push "$CTID" "$WORK/src.tar.gz" /opt/build/src.tar.gz
  pct exec "$CTID" -- bash -c "$BUILD_SCRIPT" build /opt/build
  in_ct "install -m 755 /opt/build/$APP /usr/local/bin/$APP && rm -rf /opt/build"
}

ct_addresses() { in_ct "ip -6 -o addr show scope global" 2>/dev/null | awk '!/deprecated/ {sub("/.*","",$4); print $4}'; }

need_pve() { command -v pct >/dev/null && command -v pveam >/dev/null || die "Proxmox VE introuvable. Sur une autre machine Debian, utilise --host."; }

wait_active() { # $1 = préfixe de commande
  local i
  for ((i = 0; i < 10; i++)); do
    if "$@" systemctl is-active --quiet "$APP"; then return; fi
    sleep 1
  done
  "$@" journalctl -u "$APP" -n 20 --no-pager >&2 || true
  die "le service ne démarre pas (journal ci-dessus)"
}

show_urls() {
  local a found=0
  echo
  while read -r a; do
    [[ -n $a ]] || continue
    found=1
    ok "Ouvre http://[$a]:$PORT/"
  done
  ((found)) || printf '\033[33m! Aucune adresse IPv6 reçue. Vérifie les annonces IPv6 (RA) de ta box ou relance avec --ip6 et --gw6.\033[0m\n'
}

install_ct() {
  info "Installation du speed test"
  ct_binary
  write_unit
  pct push "$CTID" "$WORK/$APP.service" "/etc/systemd/system/$APP.service" --perms 644
  in_ct "$USER_CMD; systemctl daemon-reload; systemctl enable -q --now $APP"
  wait_active pct exec "$CTID" --
  ok "Installé dans le conteneur $CTID"
  ct_addresses | show_urls
}

create_ct() {
  need_pve
  [[ -n $CTID ]] || CTID=$(pvesh get /cluster/nextid)
  ! pct status "$CTID" >/dev/null 2>&1 && ! qm status "$CTID" >/dev/null 2>&1 || die "le numéro $CTID est déjà pris"
  ip link show "$BRIDGE" >/dev/null 2>&1 || die "pont réseau introuvable : $BRIDGE (voir --bridge)"
  [[ -n $STORAGE ]] || STORAGE=$(pick_storage rootdir "aucun stockage actif n'accepte les conteneurs (voir --storage)")
  [[ -n $TMPL_STORAGE ]] || TMPL_STORAGE=$(pick_storage vztmpl "aucun stockage actif n'accepte les modèles (voir --template-storage)")

  if [[ -z $IP4 ]]; then
    # Sans IPv4 sur l'hôte, attendre un DHCP bloquerait aussi l'IPv6 du conteneur.
    if [[ -n $(ip -4 route show default 2>/dev/null || true) ]]; then IP4=dhcp; else IP4=none; fi
  fi

  info "Recherche du modèle Debian"
  local tmpl net deb=12
  [[ $(pveversion) =~ pve-manager/([0-9]+) ]] && ((BASH_REMATCH[1] >= 9)) && deb=13
  tmpl=$(pveam list "$TMPL_STORAGE" 2>/dev/null | awk '{print $1}' | sed 's|.*/||' | grep -E "^debian-$deb-standard" | sort -V | tail -n1 || true)
  if [[ -z $tmpl ]]; then
    pveam update >/dev/null || true
    tmpl=$(pveam available --section system | awk '{print $2}' | grep -E "^debian-$deb-standard" | sort -V | tail -n1 || true)
    [[ -n $tmpl ]] || die "aucun modèle Debian $deb disponible"
    info "Téléchargement de $tmpl"
    pveam download "$TMPL_STORAGE" "$tmpl" >/dev/null
  fi

  net="name=eth0,bridge=$BRIDGE,ip6=$IP6"
  [[ $IP4 == none ]] || net+=",ip=$IP4"
  [[ -z $GW4 ]] || net+=",gw=$GW4"
  [[ -z $GW6 ]] || net+=",gw6=$GW6"
  [[ -z $VLAN ]] || net+=",tag=$VLAN"

  info "Création du conteneur $CTID ($CT_HOSTNAME) sur $STORAGE"
  pct create "$CTID" "$TMPL_STORAGE:vztmpl/$tmpl" \
    --hostname "$CT_HOSTNAME" --unprivileged 1 --features nesting=1 \
    --cores 2 --memory 512 --swap 256 --rootfs "$STORAGE:4" \
    --net0 "$net" --onboot 1 >/dev/null
  CREATED=$CTID
  pct start "$CTID"

  info "Attente du réseau"
  local i
  for ((i = 0; i < 30; i++)); do
    [[ -z $(ct_addresses) ]] || break
    sleep 1
  done

  install_ct
  CREATED=""
}

case "$ACTION" in
  install) create_ct ;;
  into)
    need_pve
    [[ $(pct status "$CTID" 2>/dev/null || true) == *running* ]] || die "le conteneur $CTID n'est pas démarré"
    install_ct
    ;;
  update)
    need_pve
    [[ $(pct status "$CTID" 2>/dev/null || true) == *running* ]] || die "le conteneur $CTID n'est pas démarré"
    in_ct "test -x /usr/local/bin/$APP" || die "le speed test n'est pas installé dans le conteneur $CTID"
    info "Mise à jour dans le conteneur $CTID"
    ct_binary
    in_ct "systemctl restart $APP"
    wait_active pct exec "$CTID" --
    ok "À jour : version $(in_ct "$APP version")"
    ;;
  host)
    if [[ -n $(ss -Hltn "sport = :$PORT" 2>/dev/null || true) ]] && ! systemctl is-active --quiet "$APP"; then
      die "le port $PORT est déjà utilisé (voir --port)"
    fi
    info "Installation sur cette machine"
    host_binary
    write_unit
    install -m 644 "$WORK/$APP.service" "/etc/systemd/system/$APP.service"
    bash -c "$USER_CMD"
    systemctl daemon-reload
    systemctl enable -q "$APP"
    systemctl restart "$APP"
    wait_active env
    ok "Installé"
    host_addresses | show_urls
    ;;
  update-host)
    [[ -x /usr/local/bin/$APP ]] || die "le speed test n'est pas installé sur cette machine"
    host_binary
    systemctl restart "$APP"
    wait_active env
    ok "À jour : version $("/usr/local/bin/$APP" version)"
    ;;
  uninstall-host)
    systemctl disable -q --now "$APP" 2>/dev/null || true
    rm -f "/etc/systemd/system/$APP.service" "/usr/local/bin/$APP"
    systemctl daemon-reload
    userdel "$APP" 2>/dev/null || true
    ok "Désinstallé"
    ;;
esac
