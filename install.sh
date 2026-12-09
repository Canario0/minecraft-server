#!/bin/bash
# Install a Fabric Minecraft server on Debian/Ubuntu: Java, a dedicated user, the Fabric
# launcher, server-side mods from Modrinth, the systemd units and the mc / mc-update CLI.
#
#   ./install.sh --accept-eula [--version 26.3] [--heap 6G] [--mods "fabric-api lithium ..."]
#
#   --accept-eula   you agree to the Minecraft EULA (https://aka.ms/MinecraftEULA)
#   --version V     game version (default: newest stable version that Fabric and every mod support)
#   --heap SIZE     Java heap, e.g. 4G (default: total RAM minus 2 GB, at least 1G)
#   --mods "..."    Modrinth slugs (default: see DEFAULT_MODS)
#   --no-defaults   do not apply the baseline settings below after the first start
#
# Run as root from a checkout of this repo. Downloads and file writes under /opt/minecraft
# run as the unprivileged user; root only installs packages, units and the CLI.
set -euo pipefail

DIR=/opt/minecraft
MCUSER=minecraft
DEFAULT_MODS="fabric-api lithium ferrite-core easyauth skinrestorer essential-commands"
MR=https://api.modrinth.com/v2
FM=https://meta.fabricmc.net/v2
UA="minecraft-server-install/1.0"
FIRST_START_TIMEOUT=600

die(){ echo "ERROR: $*" >&2; exit 1; }
warn(){ echo "WARN: $*" >&2; }
step(){ echo; echo "==> $*"; }
usage(){ sed -n '2,15p' "$0"; exit 1; }
as_mc(){ runuser -u "$MCUSER" -- "$@"; }

version=""; heap=""; mods=$DEFAULT_MODS; eula=0; defaults=1
while (( $# )); do
  case $1 in
    --accept-eula) eula=1 ;;
    --version)     version=${2:?}; shift ;;
    --heap)        heap=${2:?}; shift ;;
    --mods)        mods=${2//,/ }; shift ;;
    --no-defaults) defaults=0 ;;
    -h|--help)     usage ;;
    *)             usage ;;
  esac
  shift
done

[[ $EUID -eq 0 ]] || die "run as root"
SRC=$(cd "$(dirname "$0")" && pwd)
[[ -f $SRC/bin/mc && -f $SRC/systemd/minecraft.service ]] || die "run from a checkout of the repo"
[[ -e $DIR/fabric-server-launch.jar ]] && die "already installed in $DIR; use mc-update to update"
(( eula )) || die "you must accept the Minecraft EULA (https://aka.ms/MinecraftEULA): pass --accept-eula"
[[ -z $heap || $heap =~ ^[0-9]+[MG]$ ]] || die "--heap must look like 4G or 3072M"

step "Packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y -q curl jq unzip ca-certificates

api(){ curl -fsS --retry 2 -A "$UA" "$@"; }

step "Checking versions"
# Everything is checked before anything is downloaded, so a missing mod cannot leave a half install.
games=$(api "$FM/versions/game")
stable=$(jq -r '.[]|select(.stable)|.version' <<<"$games")
declare -A releases
for p in $mods; do
  [[ $p =~ ^[A-Za-z0-9_-]+$ ]] || die "bad mod slug: $p"
  releases[$p]=$(api -G "$MR/project/$p/version" --data-urlencode 'loaders=["fabric"]' \
                 | jq -c '[.[]|select(.version_type=="release")]') || die "mod not found on Modrinth: $p"
done
missing_for(){  # missing_for <game version> -> mods without a release for it
  local p out=""
  for p in $mods; do
    jq -e --arg v "$1" 'any(.[]; .game_versions|index($v))' <<<"${releases[$p]}" >/dev/null || out+="$p "
  done
  echo "$out"
}
if [[ -z $version ]]; then
  for v in $stable; do
    [[ -z $(missing_for "$v") ]] && { version=$v; break; }
  done
  [[ -n $version ]] || die "no stable game version is supported by all of: $mods"
  newest=$(head -1 <<<"$stable")
  [[ $version == "$newest" ]] || echo "Newest is $newest, but not every mod supports it yet ($(missing_for "$newest")); using $version"
else
  grep -qxF "$version" <<<"$stable" || die "Fabric has no stable support for $version"
  m=$(missing_for "$version"); [[ -z $m ]] || die "no release for $version: $m"
fi
loader=$(api "$FM/versions/loader/$version" | jq -r '[.[]|select(.loader.stable)][0].loader.version')
installer=$(api "$FM/versions/installer" | jq -r '[.[]|select(.stable)][0].version')
jurl=$(api https://piston-meta.mojang.com/mc/game/version_manifest_v2.json | jq -r --arg v "$version" '.versions[]|select(.id==$v)|.url')
java_major=$(api "$jurl" | jq -r '.javaVersion.majorVersion')
echo "Minecraft $version, Fabric loader $loader, installer $installer, Java $java_major"

pkg="openjdk-${java_major}-jre-headless"
apt-cache show "$pkg" >/dev/null 2>&1 || die "$pkg is not available from apt on this system; install Java $java_major and rerun"
apt-get install -y -q "$pkg"

step "User and directory"
id "$MCUSER" >/dev/null 2>&1 || useradd -r -m -d "$DIR" -s /usr/sbin/nologin "$MCUSER"
install -d -o "$MCUSER" -g "$MCUSER" -m 750 "$DIR"
[[ -z $(find "$DIR" ! -user "$MCUSER" -print -quit) ]] || die "$DIR contains files not owned by $MCUSER"
cd /

step "Fabric launcher"
as_mc curl -fsSL -A "$UA" -o "$DIR/fabric-server-launch.jar" \
  "$FM/versions/loader/$version/$loader/$installer/server/jar"
as_mc sh -c "echo 'eula=true' > '$DIR/eula.txt'"

step "Mods"
as_mc mkdir -p "$DIR/mods"
for p in $mods; do
  v=$(jq -c --arg g "$version" '[.[]|select(.game_versions|index($g))][0]' <<<"${releases[$p]}")
  read -r url fn sum < <(jq -r '(.files|map(select(.primary))[0] // .files[0]) | "\(.url) \(.filename) \(.hashes.sha512)"' <<<"$v")
  [[ $fn =~ ^[A-Za-z0-9._+-]+\.jar$ ]] || die "odd file name for $p: $fn"
  as_mc curl -fsSL -A "$UA" -o "$DIR/mods/$fn" "$url"
  echo "$sum  $DIR/mods/$fn" | as_mc sha512sum -c --quiet - || die "hash mismatch for $fn"
  echo "  $p -> $fn"
done

step "systemd units and CLI"
install -m 644 "$SRC/systemd/minecraft.service" "$SRC/systemd/minecraft.socket" /etc/systemd/system/
install -d /etc/systemd/system/minecraft.service.d
install -m 644 "$SRC/systemd/minecraft.service.d/console.conf" /etc/systemd/system/minecraft.service.d/
install -m 700 "$SRC/bin/mc" "$SRC/bin/mc-update" /usr/local/bin/
if [[ -z $heap ]]; then
  mem_gb=$(( $(awk '/^MemTotal:/ {print $2}' /proc/meminfo) / 1048576 ))
  heap="$(( mem_gb > 3 ? mem_gb - 2 : 1 ))G"
fi
echo "MC_HEAP=$heap" > /etc/default/minecraft
echo "Java heap: $heap (change it in /etc/default/minecraft)"
systemctl daemon-reload

wait_done(){  # wait_done <since>
  local since=$1 out
  for ((i=0; i<FIRST_START_TIMEOUT; i+=5)); do
    sleep 5
    out=$(journalctl -u minecraft --since "$since" -o cat --no-pager)
    grep -q 'Done (' <<<"$out" && return 0
    grep -qE 'Crash report|Incompatible mods|Mod resolution failed' <<<"$out" && break
  done
  journalctl -u minecraft --since "$since" -o cat --no-pager | tail -30 >&2
  die "the server did not start; see the log above"
}

step "First start (downloads the vanilla server and generates the configs)"
since=$(date '+%Y-%m-%d %H:%M:%S')
systemctl enable --now minecraft
wait_done "$since"

if (( defaults )); then
  step "Baseline settings"
  systemctl stop minecraft
  set_kv(){  # set_kv <file> <key> <value>: change an existing "key=value" or "key = value" line
    local f=$DIR/$1 k=$2 v=$3
    [[ -f $f ]] || { warn "$1 not found, skipping $k"; return 0; }
    grep -qE "^[[:space:]]*${k}[[:space:]]*[=:]" "$f" || { warn "$k not found in $1"; return 0; }
    as_mc sed -i -E "s|^([[:space:]]*${k}[[:space:]]*[=:][[:space:]]*).*|\1${v}|" "$f"
  }
  # Private server: whitelist, no extra ports, ops get gameplay commands only
  for kv in white-list=true enforce-whitelist=true enforce-secure-profile=false \
            enable-rcon=false enable-query=false hide-online-players=true op-permission-level=2; do
    set_kv server.properties "${kv%%=*}" "${kv#*=}"
  done
  # EasyAuth: premium players skip the password; non-premium players must log in
  if [[ " $mods " == *" easyauth "* ]]; then
    set_kv config/EasyAuth/main.conf premium-auto-login true
    set_kv config/EasyAuth/main.conf offline-by-default false
    set_kv config/EasyAuth/main.conf enable-global-password false
    set_kv config/EasyAuth/main.conf debug false
    set_kv config/EasyAuth/extended.conf prevent-offline-players-with-online-usernames true
  fi
  # Essential Commands: only /tpa and its companions
  ec=$DIR/config/EssentialCommands.properties
  if [[ " $mods " == *" essential-commands "* && -f $ec ]]; then
    as_mc sed -i -E -e 's/^(enable_[a-z_]+)=.*/\1=false/' -e 's/^enable_tpa=.*/enable_tpa=true/' "$ec"
    set_kv config/EssentialCommands.properties check_for_updates false
    set_kv config/EssentialCommands.properties auto_afk_enabled false
  fi
  since=$(date '+%Y-%m-%d %H:%M:%S')
  systemctl start minecraft
  wait_done "$since"
fi

step "Done"
cat <<EOF
Server running: systemctl status minecraft
Console:        mc list   |   mc whitelist add <name>   |   journalctl -u minecraft -f -o cat
Updates:        mc-update check   |   mc-update apply
Open TCP 25565 on your firewall to let players in.
EOF
