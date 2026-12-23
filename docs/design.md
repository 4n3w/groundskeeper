# Groundskeeper: design

Status: draft, 2026-12-22. Nothing is built yet; this is what we intend to build, and why.

## The problem

A long-lived node running a general-purpose distribution needs its packages updated: kernels, firmware, libraries,
the container runtime's dependencies. Doing that safely on a Kubernetes node takes a sequence: check the cluster is
healthy, drain the node, upgrade, reboot if needed, check the node came back properly, uncordon, check the cluster is
healthy again, then the next node. People do this by hand, or with an Ansible playbook run from a laptop. Both need a
person, or at least a machine outside the cluster, every time.

The existing tools each cover part of it:

- **[kured](https://github.com/kubereboot/kured)** reboots a node when it says it needs one (`/var/run/reboot-required`),
  one at a time, inside a window, and can hold off while Prometheus alerts fire. It never installs anything: something
  else has to, usually unattended-upgrades on a live node without a drain.
- **[system-upgrade-controller](https://github.com/rancher/system-upgrade-controller)** runs a privileged container on
  each node a `Plan` selects, with cordon and drain, a set number at a time. It's built for upgrading Kubernetes
  (k3s, RKE2). A `Plan` runs when its `version` changes, so a weekly OS update means bumping it every week, and then
  every selected node drains whether it has updates or not. Health checks between nodes have to be written into a
  `prepare` image of your own.
- **[NodeWright](https://github.com/NVIDIA/nodewright)** (formerly Skyhook) installs and configures host software
  declaratively at fleet scale: packages with semver versions, stages with checks, interruption budgets, batches. Each
  package version runs once per node, so recurring updates need a version bump each time; "only drain when there's
  something to do" is on its roadmap (a preflight stage) but not built. Its rollouts stop on failed packages, not on
  the cluster's alerts. It runs two replicas with admission webhooks, which is a lot for a small cluster.
- **The distribution's own tools** (unattended-upgrades, dnf-automatic) install updates without draining, so a service
  can restart under running pods, and leave the reboot to someone else.

What's missing is the whole sequence, run unattended, with two properties none of them has together:
**it only touches nodes that need it**, and **it moves on only when the cluster's own alerts say it's healthy**.

## Goals

1. **Pending-aware.** Each node reports what it has pending. A run works only on nodes with updates or a reboot pending.
2. **Gated on the cluster's health.** Before each node and after it, no alerts pending or firing (with a filter for
   the ones that don't count), as kured does for reboots. Optionally, HTTP checks of your own.
3. **One node at a time**, inside a weekly window, in an order you set: for example the workers first, then the
   control-plane nodes.
4. **Works alongside kured.** It takes kured's lock for each node it works on, so the two never drain at once.
5. **Hooks before and after each node**, chosen by node labels: an etcd snapshot on a control-plane node, a boot
   partition backup, checks after the reboot (a kernel module loaded, an interface up).
6. **apt and dnf** from the first release.
7. **Stops on failure.** The node stays cordoned, the run is marked failed, and an event, a condition and a metric
   say why. No automatic retry.
8. **Small.** One controller replica, no admission webhooks, arm64 and amd64 images, under 64 MiB per agent. Applies
   cleanly from GitOps tools (Flux, Argo CD), dry runs included.

## Non-goals

- **Upgrading Kubernetes itself.** Use system-upgrade-controller, or your distribution's tooling.
- **Image-based operating systems** (Talos, Flatcar, Bottlerocket, Fedora CoreOS). They have their own update mechanisms.
- **Installing or configuring arbitrary host software.** That's NodeWright's job. Groundskeeper only applies the
  updates the package manager already offers.
- **Bootloader and firmware updates.** Too hard to undo to run unattended; hold those packages and do them by hand.
- **Large fleets, batches, multiple tenants.** One node at a time, cluster-admin only.

## How it works

Two parts, both in one image:

- **The agent**, a DaemonSet on every node it manages. Privileged, with the host's root filesystem mounted, so it can
  run the package manager in the host's root (`chroot`). It:
  - checks for updates every 15 minutes, from the package manager's cache only (a simulated `apt-get dist-upgrade`,
    or `dnf -C list --upgrades`), and whether a reboot is required. It never fetches: the node's own timers
    (`apt-daily`, `dnf-makecache`) keep the cache fresh, and the status says how fresh. For the read-only agent the
    host's root is mounted read-only, with a small scratch `/tmp` of the agent's own over it (apt writes a temporary
    file there to check signatures);
  - reports that in a `NodeUpdateStatus` per node, and as Prometheus metrics;
  - does the work on its own node when the controller asks: hooks, the upgrade, the reboot, the checks after it.
- **The controller**, a Deployment with one replica. It reads the policy, opens the window, picks the nodes, checks the
  gates, holds kured's lock, cordons and drains, and records each node's progress. All its state is in the cluster,
  in the resources below, so it carries on where it left off when its own node is drained and it moves.

### A run, step by step

For each node with something pending, in the policy's order:

1. **Gate before.** No alerts pending or firing beyond the filter, every node Ready, none cordoned by anyone else,
   and any HTTP checks passing. If the gate doesn't pass within `gates.maxWait`, the run stops there, with nothing
   touched, and says why.
2. **Take kured's lock** (an annotation on kured's DaemonSet). If kured holds it, wait.
3. **Hooks before**, on the node, for the hooks whose selector matches it.
4. **Cordon and drain**, through the eviction API, respecting PodDisruptionBudgets, with a timeout.
5. **Upgrade**, with the policy's held packages left alone.
6. **Reboot** if the package manager says one is needed (or always, or never, per policy). The agent records the
   boot ID before, so the controller can tell the reboot happened.
7. **Checks after**: the node Ready with a new boot ID, then the hooks after (your own checks on the node).
8. **Uncordon**, release kured's lock.
9. **Gate after**: the same as before, plus `gates.settle` (for example 5 minutes) with the alerts clear, so a
   problem that takes a few minutes to show is caught before the next node starts.

Then the next node. A failure at any step stops the whole run: later nodes wait for the next window, or for someone
to resume the run.

### Control-plane nodes

Control-plane nodes run one at a time like the others, last by default. For etcd clusters, a built-in check after
each one waits until the API server's `/readyz` passes and the node's etcd member is healthy again. The etcd
snapshot is a hook, since how you take one depends on the distribution (`k3s etcd-snapshot save`, `etcdctl`).

## The resources

All cluster-scoped, in the group `groundskeeper.4n3w.github.io`, starting at `v1alpha1`.

### `UpdatePolicy`: what to update, when, and how carefully

```yaml
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: UpdatePolicy
metadata:
  name: weekly
spec:
  nodeSelector: {}                 # all nodes
  window:
    days: [Tue]
    start: "10:30"
    end: "16:00"                   # no new node starts after this
    timeZone: Europe/Berlin
  order:                           # groups run in this order, one node at a time throughout
    - selector:
        matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: DoesNotExist}]
    - selector:
        matchLabels: {node-role.kubernetes.io/control-plane: "true"}
  gates:
    prometheus:
      url: http://prometheus-operated.monitoring:9090
      ignoreAlerts: ["^Watchdog$", "^InfoInhibitor$"]   # regexes on alertname
      includePending: true
    http:
      - url: http://status.monitoring.svc/health
    settle: 5m
    maxWait: 2h
  kured:
    lock: true                     # namespace and name default to kube-system/kured
    namespace: kured
    name: kured
  packages:
    hold: [rpi-eeprom]             # never upgraded by Groundskeeper
  reboot: IfRequired               # IfRequired | Always | Never
  drain:
    timeout: 15m
    deleteEmptyDirData: true
  hooks:
    - name: etcd-snapshot
      when: Before
      selector:
        matchLabels: {node-role.kubernetes.io/control-plane: "true"}
      command: ["k3s", "etcd-snapshot", "save", "--name", "pre-os-update"]
      timeout: 5m
    - name: memory-cgroup
      when: After
      command: ["grep", "-qw", "memory", "/sys/fs/cgroup/cgroup.controllers"]
  onFailure: StopAndLeaveCordoned  # or StopAndUncordon
  suspend: false
```

Hooks run in the host's root as root. They're plain commands in the policy, not images, so what runs on your nodes
is in one place you can read.

### `NodeUpdateStatus`: what each node has pending, written by its agent

```yaml
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: NodeUpdateStatus
metadata:
  name: node-a                     # the Node's name
status:
  packageManager: apt
  checkedAt: "2026-12-22T09:00:00Z"
  pending: 14
  packages: [{name: linux-image-rpi-2712, from: "1:6.12.115-1", to: "1:6.12.119-1"}, ...]
  rebootRequired: false
  bootID: 5b1c...
```

### `UpdateRun`: one window's run, written by the controller

```yaml
apiVersion: groundskeeper.4n3w.github.io/v1alpha1
kind: UpdateRun
metadata:
  name: weekly-20261222
spec:
  policy: weekly
status:
  phase: Running                   # Running | Succeeded | Failed | Incomplete (the window closed) | NothingToDo
  nodes:
    - name: node-a
      phase: Done                  # Waiting | GateBefore | Hooks | Draining | Upgrading | Rebooting | Checking | GateAfter | Done | Failed
      packages: 14
      kernel: {from: 6.12.115, to: 6.12.119}
      startedAt: ...
      finishedAt: ...
    - name: node-b
      phase: GateBefore
      message: "waiting: alert KubePodCrashLooping firing"
```

`kubectl get updateruns` is the history. A failed run stays `Failed` until someone fixes the cause and sets
`spec.resume: true`, or the next window starts a new run (configurable: a failed run can block new ones).

## Working alongside kured

kured keeps its lock in an annotation on its own DaemonSet (`weave.works/kured-node-lock`, a JSON object with the
holder's node ID). Groundskeeper takes the same lock for each node it works on, with its own ID as holder, and only
when it's free. kured then won't reboot another node meanwhile, and Groundskeeper waits while kured holds it. With
the lock taken, Groundskeeper also does the reboot itself, so a node it updates isn't then rebooted a second time by
kured: the reboot-required flag is gone after the reboot.

## Security

Creating or changing an `UpdatePolicy` is root on every node it selects: hooks run as root on the host, and the agent
is privileged. So:

- Only cluster administrators should be able to write `UpdatePolicy`. The Helm chart grants nothing to anyone else.
- The agent has no API rights beyond reading its policy and writing its own `NodeUpdateStatus`. It doesn't drain.
- The controller can cordon nodes, evict pods, and patch kured's DaemonSet's annotations in kured's namespace. It
  runs nothing on hosts itself.
- Images are signed, with provenance and an SBOM, and pinned by digest in the chart.
- Package sources are the node's own. Groundskeeper never adds repositories or keys.

## Observability

- Metrics, from the agent: pending packages per node, reboot required, last check. From the controller: the current
  run's phase, each node's phase, the last run's outcome and time.
- Events on the Node and the `UpdateRun` at each step.
- A Node condition `GroundskeeperUpdating` while a node is being worked on.
- Example alerts in the chart: a run failed, a node cordoned by Groundskeeper for over an hour, updates pending for
  over two windows.

## Testing

Kind and k3d clusters can't reboot a node, so:

- Unit tests for the controller's state machine, gates and ordering.
- An end-to-end suite on throwaway VMs (k3s on three or four QEMU or Lima VMs, Debian and Fedora), run in CI, which
  upgrades and reboots for real, and fails a gate on purpose.
- A dry-run mode for a real cluster: the whole run, gates and all, with no drain, upgrade or reboot, logging what it
  would do.

## Milestones

1. **The agent, read-only:** `NodeUpdateStatus` and metrics. Useful on its own: pending updates per node, in Prometheus.
   Built 2026-12-23 (README → The agent, read-only).
2. **The controller, dry run:** windows, order, gates, kured's lock, an `UpdateRun` that does everything but drain,
   upgrade and reboot. Built 2026-12-23 (README → The controller, dry run). Decided on the way:
   - **A dry run checks kured's lock but doesn't take it,** so a rehearsal never holds up kured. Its RBAC has no
     write on Nodes, Pods or DaemonSets, so it can't change anything whatever the policy says.
   - **One run at a time across all policies,** so two policies never work on nodes at once.
   - **A node with no status, or a failed check, is in the plan,** and its turn waits for a good status: a broken agent
     stops the run rather than leaving the node out unnoticed.
   - **A closed window stops new nodes, and nodes still at their first gates:** nothing has been done to them. The
     run ends `Incomplete`.
   - **The drain preview** is `kubectl drain --ignore-daemonsets`'s choice of pods, with what would hold it up: a
     PodDisruptionBudget allowing no disruption now, a pod with no controller, emptyDir data unless allowed. The
     controller is on that list for its own node, so real runs must survive draining it (milestone 3).
3. **Real runs, worker nodes, apt.**
4. **Hooks and control-plane nodes**, with the etcd check.
5. **dnf.**
6. **Chart, signed images, docs, a first release.**

## Open questions

- ~~**Language**~~ Go, settled: client-go without controller-runtime. The controller is one loop every 30 seconds
  around a pure function (`Advance`: the run, the policy and what it observed in; the run moved on out), so every
  path through a run is a unit test, and the rest is a few reads and one status write.
- ~~**The agent's update check**~~ Settled in milestone 1: it reads the cache every 15 minutes and never fetches; the
  node's own timers refresh the cache. Before a run, the controller may ask for a fresh fetch.
- **Pending updates only from the agent, or also from node-exporter's existing `apt_package_pending_info`?** The agent
  is the only source that also covers dnf in one shape, so probably the agent only.
- **Should a failed run block future windows** by default? Safer, but a node with one broken package would then hold
  every other node's updates until someone looks.
- **kured's lock with `concurrency` above 1** uses a different annotation format. Support both, or require 1?
