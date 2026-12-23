# Groundskeeper

**Unattended OS updates for small Kubernetes clusters, one node at a time, only when the cluster is healthy.**

> **Status: milestone 1 of 6, [the agent](#the-agent-read-only).** It reports what each node has pending, and
> changes nothing. The rest is [the design](docs/design.md); open an issue if it's missing something you'd need.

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

Three things it does today, with the agent alone:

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

And one it's being built for (milestones 2 to 5): **patch Tuesday, unattended.** Each week, inside a window you set,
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
set to one you've built (`docker buildx build --platform linux/arm64,linux/amd64 .`); released images come with
milestone 6. On a node, without Kubernetes: `groundskeeper agent --host-root=/ --once --print --no-kube`.

Tested in CI against a Debian 13 and a Fedora 44 root with updates pending, run as the DaemonSet runs it
(`test/rehearsal/run.sh`).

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
