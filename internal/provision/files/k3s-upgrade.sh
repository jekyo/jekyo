#!/bin/bash
# Moves this server's k3s one version forward: swap the binary, restart,
# check. The service unit and its flags are left alone, which re-running
# the k3s installer would not do. Any failure restores the previous binary
# and the datastore copied while k3s was stopped.
set -u
version=$1
bin=/usr/local/bin/k3s
data=/var/lib/rancher/k3s/server
work=/var/lib/jekyo/k3s-upgrade
kc() { $bin kubectl "$@"; }
die() { echo "$*"; exit 1; }

system_ready() {
  kc -n kube-system rollout status deploy/coredns --timeout="$1" >/dev/null 2>&1 || { echo "coredns is not ready"; return 1; }
  kc -n projectcontour rollout status deploy/contour --timeout="$1" >/dev/null 2>&1 || { echo "contour is not ready"; return 1; }
  kc -n projectcontour rollout status ds/envoy --timeout="$1" >/dev/null 2>&1 || { echo "envoy is not ready"; return 1; }
}

# node_runs <version>: the node has registered as that version and is Ready
node_runs() {
  for _ in $(seq 1 100); do
    [ "$(kc get nodes -o 'jsonpath={.items[0].status.nodeInfo.kubeletVersion} {.items[0].status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" = "$1 True" ] && return 0
    sleep 3
  done
  echo "the node did not become ready on $1"
  return 1
}

old=$($bin --version | awk 'NR==1{print $3}')
[ -n "$old" ] || die "k3s is not installed"
[ "$(kc get nodes --no-headers | wc -l)" = 1 ] || die "only single-server clusters can be upgraded"
system_ready 30s || die "refusing to upgrade an unhealthy server; nothing was changed"

case $(uname -m) in
  x86_64) asset=k3s sums=sha256sum-amd64.txt ;;
  aarch64) asset=k3s-arm64 sums=sha256sum-arm64.txt ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac
url=https://github.com/k3s-io/k3s/releases/download/${version/+/%2B}
mkdir -p "$work" && chmod 700 "$work"
curl -fsSL --retry 3 -o "$work/new" "$url/$asset" || die "downloading k3s $version failed; nothing was changed"
want=$(curl -fsSL --retry 3 "$url/$sums" | awk -v a="$asset" '$2==a{print $1}')
[ -n "$want" ] && echo "$want  $work/new" | sha256sum -c --quiet - || die "checksum mismatch for k3s $version; nothing was changed"
chmod 755 "$work/new"

need=$(( $(du -sk "$data/db" | cut -f1) + 200000 ))
[ "$(df -Pk "$work" | awk 'NR==2{print $4}')" -gt "$need" ] || die "not enough free disk for a datastore copy; nothing was changed"

save=$work/from-$old
rm -rf "$save" && mkdir -p "$save"
systemctl stop k3s || die "could not stop k3s"
if ! { cp -a "$data/db" "$data/token" "$save/" && cp -a $bin "$save/k3s"; }; then
  systemctl start k3s
  die "copying the datastore failed; nothing was changed"
fi

rollback() {
  echo "rolling back to $old"
  systemctl stop k3s
  install -m 755 "$save/k3s" $bin
  rm -rf "$data/db" && cp -a "$save/db" "$data/db"
  systemctl start --no-block k3s
  node_runs "$old" && die "upgrade to $version failed; $old is running again"
  die "upgrade to $version failed and $old did not come back; the previous binary and datastore are in $save"
}

mv -f "$work/new" $bin
systemctl start --no-block k3s
node_runs "$version" || rollback
sleep 20 # k3s re-applies its bundled components shortly after start
system_ready 300s || rollback
# keep only the copy for the version just left
find "$work" -mindepth 1 -maxdepth 1 -name 'from-*' ! -name "from-$old" -exec rm -rf {} +
echo "now running $version"
