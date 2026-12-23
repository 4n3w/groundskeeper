#!/bin/sh
# Rehearses the agent against a Debian and a Fedora root with updates pending, the way the DaemonSet runs it: the
# whole container read-only but a small /host/tmp, all capabilities dropped but SYS_CHROOT, a 256 MiB memory limit, no
# network. Prints each status.
set -eu
cd "$(dirname "$0")/../.."
docker build -q -t groundskeeper:test . >/dev/null
for h in debian:trixie-20260610 fedora:44; do
  tag=groundskeeper-rehearsal:$(echo "$h" | tr ':' '-')
  docker build -q --build-arg HOST="$h" -t "$tag" test/rehearsal >/dev/null
  echo "== $h"
  out=$(docker run --rm --read-only --user 0 --cap-drop ALL --cap-add SYS_CHROOT --security-opt no-new-privileges \
    --tmpfs /host/tmp:size=16m --memory 256m --network none "$tag" agent --once --print --no-kube --host-root=/host)
  echo "$out"
  # Both images are months old, so each has updates pending: none found means the agent missed them.
  echo "$out" | grep -q '"pending": [1-9]' || { echo "FAIL: $h: no updates found"; exit 1; }
done
