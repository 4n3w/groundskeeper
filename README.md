# Groundskeeper

**Unattended OS updates for small Kubernetes clusters, one node at a time, only when the cluster is healthy.**

> **Status: milestone 2 of 6.** [The agent](#the-agent-read-only) reports what each node has pending, and
> [the controller](#the-controller-dry-run) rehearses each window's run without doing it. Neither changes anything on
> a node yet. The rest is [the design](docs/design.md); open an issue if it's missing something you'd need.

Every week, Groundskeeper finds the nodes that have package updates or a reboot pending. It then works through them,
one at a time, inside a maintenance window you choose. On each node it:

1. **Waits for the cluster to be healthy:** no Prometheus alerts pending or firing, except the ones you say don't count.
2. **Takes [kured](https://kured.dev)'s lock**, so the two never drain at the same time.
3. **Runs your hooks first:** an etcd snapshot on a control-plane node, a backup of the boot partition.
4. **Cordons and drains** the node, respecting PodDisruptionBudgets.
5. **Upgrades its packages** with apt or dnf, and reboots it if needed.
6. **Waits for it to come back:** Ready, your checks after the reboot, and the alerts clear again. Only then does it uncordon the node and move to the next one.

If anything fails, it stops: the node stays cordoned, and the run is marked failed with an event and a metric your
alerts can pick up. A week with nothing pending changes nothing.

## Use cases

Four things it does today:

1. **See what every node has pending, in one place.** `kubectl get nodeupdatestatuses` lists each node's pending and
   security updates, and whether it needs a reboot; the same numbers are Prometheus metrics, for a Grafana panel.
2. **Hear when security updates sit too long.** An alert on the metrics, such as:
   ```yaml
   - alert: SecurityUpdatesWaiting
     expr: groundskeeper_security_updates_pending > 0
     for: 3d
     annotations:
       summary: "{{ $labels.node }} has had {{ $value }} security updates pending for 3 days"
   - alert: GroundskeeperCheckFailing
     expr: groundskeeper_last_check_success == 0 or time() - groundskeeper_last_check_timestamp_seconds > 3600
     for: 1h
   ```
3. **Know which nodes need a reboot, and why**, Fedora's included: it writes no flag, so the agent compares the kernel
   installed last with the one running.
4. **Rehearse patch Tuesday.** A dry-run policy goes through each week's window as a real run would: which nodes, in
   what order, whether the alerts and kured's lock would have let each one start, what its drain would evict and what
   would hold it up (a PodDisruptionBudget, a pod with no controller). It records all that in an `UpdateRun`, and
   touches nothing.

And one it's being built for (milestones 3 to 5): **patch Tuesday, unattended.** Each week, inside a window you set,
upgrade only the nodes with something pending, one at a time, each only while the cluster's alerts are clear.

It isn't meant to be more than that: no fleets, no image-based systems, no Kubernetes upgrades. The table at the end
says what to use for those.

## Prerequisites

What each use case needs that Groundskeeper doesn't include.

**For any of them:**
- **Nodes on apt or dnf:** Debian, Ubuntu, Raspberry Pi OS, or Fedora and its family. arm64 or amd64.
- **The node's own cache refresh:** `apt-daily.timer` or `dnf-makecache.timer`, both on by default. The agent never
  fetches, so without one its counts go stale; `cacheUpdatedAt` shows how stale.
- **Room for a privileged-ish pod:** a hostPath of `/`, root, and `CAP_SYS_CHROOT`. Where Pod Security is enforced,
  label its namespace `pod-security.kubernetes.io/enforce: privileged`.
- **On SELinux hosts** (Fedora, enforcing), the SELinux type `spc_t`, as `deploy/agent.yaml` sets. Confined as a
  container, dnf can't read host files with some labels, and the agent reports "no cache for repository".
- **Kubernetes 1.32 or later** for `deploy/agent-own-node-policy.yaml` (the node name in a pod's token). The agent itself
  runs on older versions.

**For each:**

| Use case | Also needs |
|---|---|
| 1. Pending in one place | `kubectl`. For the metrics, Prometheus: the Prometheus Operator for a PodMonitor, or a scrape config of your own. Grafana or similar for a panel. |
| 2. Alerts on security updates | Prometheus's alert rules, Alertmanager, and somewhere it sends them (email, Slack, Pushover). |
| 3. Reboots, and why | On Debian, something that flags reboots the packages don't. Debian's own `/run/reboot-required` comes only from a few packages, the kernel and dbus among them. A library update that leaves running services on its old code flags nothing, unless a tool such as `needrestart` writes a flag; pass that file with `--reboot-required-file`. On Fedora, the agent only compares kernels. |
| 4. Rehearsals | Anything serving Prometheus's `/api/v1/alerts`, for the alert gate (optional: without it, the gate checks only that every node is Ready and none is cordoned). kured if you want its lock checked. |

## The agent, read-only

One pod per node (`deploy/agent.yaml`) reports what the node has pending, from its package manager's cache, as a
`NodeUpdateStatus` named after the node and as Prometheus metrics on port 9741:

```
$ kubectl get nodeupdatestatuses
NAME     MANAGER   PENDING   SECURITY   REBOOT   CHECKED
node-a   apt       30        21         false    2m
node-b   dnf       41        19         true     2m
```

- **It changes nothing:** the host's root is mounted read-only, and it runs the host's own `apt-get -s dist-upgrade`
  (a simulation) or `dnf -C list --upgrades` (the cache only). It fetches nothing either: the node's own timers
  (`apt-daily`, `dnf-makecache`) keep the cache fresh, and `cacheUpdatedAt` says how fresh.
- **A reboot is needed** when `/run/reboot-required` exists (`--reboot-required-file` adds others, such as kured's
  sentinel), or on Fedora when a kernel newer than the running one is installed.
- **Metrics:** `groundskeeper_updates_pending`, `groundskeeper_security_updates_pending`, `groundskeeper_reboot_required`,
  `groundskeeper_package_pending_info` (one series per package; `--package-metrics=false` turns it off),
  `groundskeeper_last_check_success`, `groundskeeper_last_check_timestamp_seconds` and
  `groundskeeper_package_cache_timestamp_seconds`, each labelled with its node.
- **Privileges:** root in its container, for `chroot`, with every capability dropped except `CAP_SYS_CHROOT`. RBAC lets
  it read Nodes and write NodeUpdateStatuses; `deploy/agent-own-node-policy.yaml` limits each agent to its own node's.
- **Footprint:** about 15 MiB idle; a check takes a few seconds and up to 96 MiB with apt, 192 MiB with dnf5.

Install: `kubectl apply -f deploy/crds/ -f deploy/agent.yaml -f deploy/agent-own-node-policy.yaml`, with the image
set to a release (`ghcr.io/4n3w/groundskeeper:<tag>`, arm64 and amd64) or one you've built. On a node, without
Kubernetes: `groundskeeper agent --host-root=/ --once --print --no-kube`.

Tested in CI against a Debian 13 and a Fedora 44 root with updates pending, run as the DaemonSet runs it
(`test/rehearsal/run.sh`).

## The controller, dry run

One replica (`deploy/controller.yaml`) runs your `UpdatePolicy`s (`deploy/examples/weekly-dry-run.yaml`). When a
policy's window opens, it plans an `UpdateRun` from the agents' statuses: the nodes with something to do, in the
policy's order. Then it takes them one at a time:

1. **The gates before:** the node's status fresh and its last check good, every node Ready and none cordoned, no
   Prometheus alerts firing (or pending, with `includePending`) beyond those you ignore, your HTTP checks passing, and
   kured's lock free. A node waits up to `gates.maxWait` (2 hours by default), then the run stops as Failed.
2. **What it would do,** recorded as the node's steps: take kured's lock, run the hooks that match the node, cordon and
   drain (the pods it would evict, and what would hold the drain up), upgrade (how many packages, held ones, a new
   kernel), reboot or not, uncordon.
3. **The gates after,** passing for `gates.settle` (5 minutes by default) without a break. An alert in that time starts
   the settle over.

No new node starts once the window has closed: the run ends Incomplete, and the rest wait for the next window.

```
$ kubectl get updateruns
NAME              POLICY   PHASE       DRY RUN   UP TO DATE   STARTED
weekly-20261229   weekly   Succeeded   true      7            3h
$ kubectl get updaterun weekly-20261229 -o yaml   # each node's steps
```

- **A dry run changes nothing, and couldn't:** the controller's RBAC lets it read Nodes, Pods,
  PodDisruptionBudgets and kured's DaemonSet, and write only UpdateRuns, Events and its own Lease. It checks that
  kured's lock is free, but doesn't take it. Policies without `dryRun: true` get a run that fails at once, until real
  runs come in milestone 3.
- **One run at a time,** across all policies. Its state is all in the `UpdateRun`, so a controller restarted mid-run
  carries on from it. `spec.resume: true` restarts a Failed run at the node that failed.
- **Its record:** Events on each run (`kubectl describe updaterun`), and metrics on port 9742:
  `groundskeeper_run_info` (each policy's latest run and its phase), `groundskeeper_run_nodes` (its nodes by phase) and
  `groundskeeper_run_finished_timestamp_seconds`.
- **Footprint:** about 30 MiB; it looks every 30 seconds (`--interval`).

Install: `kubectl apply -f deploy/crds/ -f deploy/controller.yaml`, then a policy. Rehearsed in CI on a two-node k3s
(`test/rehearsal/controller.sh`): the order, waiting for an alert and for kured's lock, settling, an alert while
settling, a restart mid-run, the drain preview, and that nothing was touched.

## Who it's for

Clusters whose nodes are long-lived machines running a general-purpose distribution (Debian, Raspberry Pi OS, Ubuntu,
Fedora), without spare capacity to replace nodes instead of updating them: homelabs, edge sites, small on-prem
clusters. It's meant to be small enough to run on a Raspberry Pi.

## When to use something else

| You want | Use |
|---|---|
| Reboots only, when a node says it needs one | [kured](https://github.com/kubereboot/kured). Groundskeeper works alongside it |
| Kubernetes itself upgraded (k3s, RKE2) | [system-upgrade-controller](https://github.com/rancher/system-upgrade-controller) |
| Host software installed or configured declaratively, at fleet scale | [NodeWright](https://github.com/NVIDIA/nodewright) |
| An image-based OS (Talos, Flatcar, Bottlerocket) | that OS's own update mechanism |
| Security updates only, no drain | the distribution's own: unattended-upgrades, dnf-automatic |

[The design](docs/design.md) explains the differences in more detail.

## License

[Apache 2.0](LICENSE).
