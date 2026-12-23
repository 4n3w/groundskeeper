#!/usr/bin/env bash
# Rehearses the controller's dry run on a throwaway two-node k3s in Docker: a server (the control plane) and an agent
# (a worker), a stand-in Prometheus whose alerts the script sets, and a stand-in kured DaemonSet for the lock. It
# checks the run goes worker first, waits for an alert and for kured's lock, settles after each node, starts over
# when an alert fires while settling, records what it would do, and touches nothing: no cordon, no eviction, the
# lock left alone, and RBAC that couldn't anyway. Needs Docker with privileged containers. Everything it starts is
# removed when it exits.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
K3S_IMAGE=${K3S_IMAGE:-rancher/k3s:v1.37.4-k3s1}
BUSYBOX_IMAGE=${BUSYBOX_IMAGE:-busybox:1.37}
net=gk-ctl-test srv=gk-ctl-server agt=gk-ctl-agent prom=gk-ctl-prom
work=$(mktemp -d "${TMPDIR:-/tmp}/gk-ctl.XXXXXX")
kc=$work/kubeconfig

cleanup() {
  docker rm -f "$srv" "$agt" "$prom" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT
pause() { perl -e "select(undef,undef,undef,$1)"; }
k() { kubectl --kubeconfig "$kc" "$@"; }
fail() { echo "FAIL: $*" >&2; k get updateruns -o yaml >&2 || true; k -n groundskeeper logs deploy/groundskeeper-controller --tail=30 >&2 || true; exit 1; }
pass() { echo "ok    $*"; }
# until_ <seconds> <description> <command...>: retries the command every 2 seconds.
until_() {
  local t=$1 what=$2; shift 2
  for _ in $(seq 1 $((t / 2))); do "$@" >/dev/null 2>&1 && return 0; pause 2; done
  fail "$what (after ${t}s)"
}
run_json() { k get updaterun "$run" -o json; }
node_field() { run_json | jq -r --arg n "$1" ".status.nodes[] | select(.name == \$n) | $2"; }
is() { [ "$("${@:2}")" = "$1" ]; }
has() { "${@:2}" | grep -q -- "$1"; }
alerts() { # alerts <alertname...>: what the stand-in Prometheus serves
  local list="" a
  for a in "$@"; do list="$list${list:+,}{\"labels\":{\"alertname\":\"$a\"},\"state\":\"firing\"}"; done
  docker exec "$prom" sh -c "printf '%s' '{\"status\":\"success\",\"data\":{\"alerts\":[$list]}}' > /www/api/v1/alerts"
}

echo "Building the image"
docker build -q -t groundskeeper:rehearsal --build-arg VERSION=rehearsal "$repo" >/dev/null

echo "Starting k3s: $srv (control plane) and $agt (worker)"
docker network create "$net" >/dev/null
token=rehearsal-$RANDOM$RANDOM
docker run -d --name "$srv" --hostname "$srv" --privileged --network "$net" -p 127.0.0.1::6443 -e K3S_TOKEN="$token" \
  "$K3S_IMAGE" server --disable traefik,metrics-server,servicelb,local-storage >/dev/null
until_ 90 "the server's kubeconfig" docker exec "$srv" test -s /etc/rancher/k3s/k3s.yaml
port=$(docker port "$srv" 6443/tcp | head -1 | sed 's/.*://')
docker exec "$srv" cat /etc/rancher/k3s/k3s.yaml | sed "s#https://127.0.0.1:6443#https://127.0.0.1:$port#" > "$kc"
docker run -d --name "$agt" --hostname "$agt" --privileged --network "$net" -e K3S_TOKEN="$token" \
  -e K3S_URL="https://$srv:6443" "$K3S_IMAGE" agent >/dev/null
until_ 120 "both nodes Ready" sh -c "[ \$(kubectl --kubeconfig '$kc' get nodes --no-headers 2>/dev/null | grep -c ' Ready ') = 2 ]"
for c in "$srv" "$agt"; do docker save groundskeeper:rehearsal | docker exec -i "$c" ctr images import - >/dev/null; done

docker run -d --name "$prom" --network "$net" "$BUSYBOX_IMAGE" sh -c 'mkdir -p /www/api/v1 && touch /www/api/v1/alerts && httpd -f -p 8080 -h /www' >/dev/null
prom_ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$net\").IPAddress}}" "$prom")
alerts TestAlert

echo "Applying the CRDs, the controller, a stand-in kured and the nodes' statuses"
k apply -f "$repo/deploy/crds/" >/dev/null
until_ 60 "the CRDs established" k wait --for condition=established crd --all --timeout=5s
perl -pe 's#image: ghcr.io/4n3w/groundskeeper:dev.*#image: groundskeeper:rehearsal\n          imagePullPolicy: Never#;
  s#args: \[controller\]#args: [controller, --interval=5s]#' "$repo/deploy/controller.yaml" | k apply -f - >/dev/null
k apply -f - >/dev/null <<'EOF'
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: kured, namespace: kube-system}
spec:
  selector: {matchLabels: {app: kured}}
  template:
    metadata: {labels: {app: kured}}
    spec:
      nodeSelector: {rehearsal: no-node} # no pods: only its lock annotation matters
      containers: [{name: kured, image: registry.invalid/kured:none}]
EOF
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
for n in "$srv" "$agt"; do
  k apply -f - >/dev/null <<EOF
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: NodeUpdateStatus
metadata: {name: $n}
EOF
done
k patch nus "$srv" --subresource=status --type=merge -p "{\"status\":{\"packageManager\":\"apt\",\"checkedAt\":\"$now\",\"pending\":2,\"securityPending\":1,\"rebootRequired\":false,\"packages\":[{\"name\":\"linux-image-arm64\",\"from\":\"6.12.1\",\"to\":\"6.12.2\"},{\"name\":\"libssl3\",\"from\":\"3.5.1\",\"to\":\"3.5.2\",\"security\":true}]}}" >/dev/null
k patch nus "$agt" --subresource=status --type=merge -p "{\"status\":{\"packageManager\":\"apt\",\"checkedAt\":\"$now\",\"pending\":1,\"securityPending\":0,\"rebootRequired\":false,\"packages\":[{\"name\":\"curl\",\"from\":\"8.14.1\",\"to\":\"8.14.2\"}]}}" >/dev/null
# On the control plane, so its drain preview has a pod we know of wherever else the scheduler puts things.
k -n groundskeeper patch deploy groundskeeper-controller --type=merge -p "{\"spec\":{\"template\":{\"spec\":{\"nodeSelector\":{\"kubernetes.io/hostname\":\"$srv\"}}}}}" >/dev/null
until_ 120 "the controller ready" k -n groundskeeper rollout status deploy/groundskeeper-controller --timeout=5s
# Something on the worker for the drain preview: a Deployment its PodDisruptionBudget won't let go, with emptyDir
# data, and a pod with no controller. They run k3s's own pause image.
pause_image=$(docker exec "$srv" crictl images -o json | jq -r '.images[].repoTags[]?' | grep -m1 pause)
k apply -f - >/dev/null <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: default}
spec:
  replicas: 1
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      nodeName: $agt
      containers: [{name: web, image: $pause_image}]
      volumes: [{name: scratch, emptyDir: {}}]
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: web, namespace: default}
spec:
  minAvailable: 1
  selector: {matchLabels: {app: web}}
---
apiVersion: v1
kind: Pod
metadata: {name: bare, namespace: default}
spec:
  nodeName: $agt
  containers: [{name: bare, image: $pause_image}]
EOF
until_ 120 "the worker's pods running" sh -c "[ \$(kubectl --kubeconfig '$kc' get pods -n default --field-selector status.phase=Running --no-headers | wc -l) -ge 2 ]"

echo "The run"
k apply -f - >/dev/null <<EOF
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: UpdatePolicy
metadata: {name: rehearsal}
spec:
  dryRun: true
  window: {start: "00:00", end: "23:59", timeZone: UTC}
  order:
    - name: workers
      selector: {matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: DoesNotExist}]}
    - name: control-plane
      selector: {matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: Exists}]}
  gates:
    prometheus: {url: "http://$prom_ip:8080", ignoreAlerts: [Watchdog]}
    settle: 20s
    maxWait: 10m
  kured: {lock: true, namespace: kube-system, name: kured}
  hooks:
    - name: etcd-snapshot
      when: Before
      selector: {matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: Exists}]}
      command: [k3s, etcd-snapshot, save, --name, pre-os-update]
EOF
run=rehearsal-$(date -u +%Y%m%d)
until_ 30 "the run made" k get updaterun "$run"
is "$agt $srv" sh -c "kubectl --kubeconfig '$kc' get updaterun $run -o json | jq -r '[.status.nodes[].name] | join(\" \")'" \
  && pass "planned: the worker, then the control plane" || fail "the order: $(run_json | jq -c '[.status.nodes[].name]')"
until_ 30 "the worker waiting for the alert" has "waiting: alert TestAlert firing" node_field "$agt" .message
pass "the worker waits for the alert: $(node_field "$agt" .message)"

k -n kube-system annotate ds kured weave.works/kured-node-lock="{\"nodeID\":\"someone-else\",\"created\":\"$now\",\"TTL\":0}" >/dev/null
alerts Watchdog
until_ 30 "the worker waiting for kured's lock" is "waiting: kured's lock held by someone-else" node_field "$agt" .message
pass "the alert cleared (Watchdog ignored), it waits for kured's lock"

k -n kube-system annotate ds kured weave.works/kured-node-lock- >/dev/null
until_ 30 "the worker past its gates" is GateAfter node_field "$agt" .phase
cordoned=0
for _ in $(seq 1 30); do
  [ "$(k get nodes -o jsonpath='{.items[*].spec.unschedulable}')" = "" ] || cordoned=1
  [ "$(node_field "$agt" .phase)" = Done ] && break
  pause 2
done
is Done node_field "$agt" .phase || fail "the worker didn't settle and finish"
pass "the lock freed, the worker settled 20s and is done"
until_ 30 "the control plane started" is GateAfter node_field "$srv" .phase
alerts TestAlert
until_ 30 "the control plane waiting after" has "waiting after: alert TestAlert firing" node_field "$srv" .message
is null node_field "$srv" .settleSince || fail "settling didn't start over"
pass "an alert during the control plane's settle starts it over"
# The run's state is all in the UpdateRun: a new controller carries on from it.
old=$(k -n groundskeeper get pods -l app.kubernetes.io/component=controller -o jsonpath='{.items[0].metadata.name}')
k -n groundskeeper delete pod "$old" --wait=false >/dev/null
until_ 90 "a new controller ready" sh -c "kubectl --kubeconfig '$kc' -n groundskeeper get pods -l app.kubernetes.io/component=controller -o jsonpath='{.items[*].metadata.name}' | grep -qv '$old' && kubectl --kubeconfig '$kc' -n groundskeeper rollout status deploy/groundskeeper-controller --timeout=5s"
alerts
until_ 60 "the run Succeeded" is Succeeded sh -c "kubectl --kubeconfig '$kc' get updaterun $run -o jsonpath='{.status.phase}'"
pass "the controller restarted mid-run, and the new one finished it: $(run_json | jq -r .status.message)"

echo "What it would have done"
run_json | jq -r '.status.nodes[] | "  \(.name):", (.steps[] | "    \(.step): \(.message)")'
has "hook etcd-snapshot: would run: k3s etcd-snapshot save" sh -c "kubectl --kubeconfig '$kc' get updaterun $run -o json | jq -r --arg n $srv '.status.nodes[] | select(.name == \$n) | .steps[] | \"\(.step): \(.message)\"'" \
  && pass "the control plane's hook, and only there" || fail "no hook on the control plane"
node_field "$agt" '.steps[].step' | grep -q etcd && fail "the hook on the worker"
drain=$(node_field "$agt" '.steps[] | select(.step == "drain") | .message')
for want in "default/bare, default/web-" "default/bare has no controller" "PodDisruptionBudget web allows no disruption now" "has emptyDir data"; do
  grep -q "$want" <<<"$drain" || fail "the drain preview lacks \"$want\": $drain"
done
pass "the drain preview: the worker's two pods, and what would hold it up"
node_field "$srv" '.steps[] | select(.step == "drain") | .message' | grep -q "groundskeeper/groundskeeper-controller-" \
  && pass "and the control plane's, previewed when it started straight after the worker" || fail "the control plane's drain preview: $(node_field "$srv" '.steps[] | select(.step == "drain") | .message')"
has "the kernel linux-image-arm64 6.12.1 → 6.12.2" node_field "$srv" '.steps[].message' && pass "the kernel, and a reboot: $(node_field "$srv" .reboot)" || fail "no kernel"

echo "Touched nothing"
[ "$cordoned" = 0 ] && [ "$(k get nodes -o jsonpath='{.items[*].spec.unschedulable}')" = "" ] && pass "no node cordoned" || fail "a node was cordoned"
[ -z "$(k -n kube-system get ds kured -o jsonpath='{.metadata.annotations.weave\.works/kured-node-lock}')" ] && pass "kured's lock left free" || fail "the lock was taken"
[ "$(k get events -A --field-selector reason=Evicted --no-headers 2>/dev/null | wc -l | tr -d ' ')" = 0 ] && pass "no evictions" || fail "evictions"
sa=system:serviceaccount:groundskeeper:groundskeeper-controller
for v in "patch nodes" "create pods/eviction" "delete pods" "patch daemonsets -n kube-system" "update daemonsets -n kube-system" "update nodeupdatestatuses/status"; do
  [ "$(k auth can-i --as=$sa ${v} 2>/dev/null)" = no ] || fail "RBAC allows: $v"
done
pass "RBAC can't patch nodes, evict, delete pods, touch kured's DaemonSet or write statuses"

echo "Its record"
reasons=$(k -n default get events --field-selector involvedObject.kind=UpdateRun -o json | jq -r '[.items[].reason] | unique | join(" ")')
for r in RunStarted NodeStarted Waiting Settling NodeDone RunSucceeded; do
  grep -qw "$r" <<<"$reasons" || fail "no $r event (got: $reasons)"
done
pass "Events: $reasons"
k -n groundskeeper get lease groundskeeper-controller >/dev/null && pass "its Lease"
k -n groundskeeper port-forward deploy/groundskeeper-controller 19742:9742 >/dev/null 2>&1 &
pf=$!
until_ 20 "the metrics" curl -sf http://127.0.0.1:19742/metrics
metrics=$(curl -s http://127.0.0.1:19742/metrics)
kill "$pf"
grep -q "groundskeeper_run_info{dry_run=\"true\",phase=\"Succeeded\",policy=\"rehearsal\",run=\"$run\"} 1" <<<"$metrics" || fail "groundskeeper_run_info"
grep -q 'groundskeeper_run_nodes{phase="Done",policy="rehearsal"} 2' <<<"$metrics" || fail "groundskeeper_run_nodes"
pass "metrics; resident memory $(awk '/^process_resident_memory_bytes/ {printf "%.0f MiB", $2/1048576}' <<<"$metrics")"

echo "A policy that isn't a dry run"
k apply -f - >/dev/null <<'EOF'
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: UpdatePolicy
metadata: {name: real}
spec:
  window: {start: "00:00", end: "23:59"}
EOF
until_ 30 "its run Failed" is Failed sh -c "kubectl --kubeconfig '$kc' get updaterun real-$(date -u +%Y%m%d) -o jsonpath='{.status.phase}'"
pass "refused: $(k get updaterun "real-$(date -u +%Y%m%d)" -o jsonpath='{.status.message}')"
k get updateruns
echo "Rehearsal passed"
