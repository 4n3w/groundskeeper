# Groundskeeper

**Unattended OS updates for small Kubernetes clusters, one node at a time, only when the cluster is healthy.**

> **Status: design.** Nothing here runs yet. Read [the design](docs/design.md), and open an issue if it's missing
> something you'd need.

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
