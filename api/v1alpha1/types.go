// Package v1alpha1 holds Groundskeeper's API types.
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	Group   = "groundskeeper.4n3w.github.io"
	Version = "v1alpha1"
)

// NodeUpdateStatusResource is the resource the agent writes, one per Node, named after it.
var NodeUpdateStatusResource = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "nodeupdatestatuses"}

// NodeUpdateStatus is what a node has pending: package updates, and whether it needs a reboot. Cluster-scoped, named
// after its Node, owned by it (so it goes when the Node does), and written only by the agent on that node.
type NodeUpdateStatus struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            NodeUpdateStatusStatus `json:"status,omitempty"`
}

type NodeUpdateStatusStatus struct {
	// PackageManager is apt or dnf.
	PackageManager string `json:"packageManager,omitempty"`
	// CheckedAt is when the agent last looked.
	CheckedAt *metav1.Time `json:"checkedAt,omitempty"`
	// CacheUpdatedAt is when the node's package manager last fetched its repositories' metadata. The agent reads that
	// cache and never fetches, so this is how fresh Pending is.
	CacheUpdatedAt *metav1.Time `json:"cacheUpdatedAt,omitempty"`
	// Pending counts the packages with a newer version available, SecurityPending those from a security repository or
	// named in a security advisory.
	Pending         int `json:"pending"`
	SecurityPending int `json:"securityPending"`
	// Packages lists them.
	Packages []PendingPackage `json:"packages,omitempty"`
	// RebootRequired is true when the node needs a reboot to run what's installed, RebootReasons says why.
	RebootRequired bool     `json:"rebootRequired"`
	RebootReasons  []string `json:"rebootReasons,omitempty"`
	// BootID and Kernel identify the running boot.
	BootID string `json:"bootID,omitempty"`
	Kernel string `json:"kernel,omitempty"`
	// Error is set when the last check failed; the rest is then from the check before.
	Error string `json:"error,omitempty"`
}

type PendingPackage struct {
	Name     string `json:"name"`
	Arch     string `json:"arch,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to"`
	Origin   string `json:"origin,omitempty"`
	Security bool   `json:"security,omitempty"`
}

// UpdatePolicyResource and UpdateRunResource are the controller's: the policy someone writes, and the runs it makes.
var (
	UpdatePolicyResource = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "updatepolicies"}
	UpdateRunResource    = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "updateruns"}
)

// UpdatePolicy says which nodes to update, in which window, in what order, and how carefully. Cluster-scoped. Writing
// one is root on every node it selects, so only cluster administrators should be able to.
type UpdatePolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UpdatePolicySpec `json:"spec"`
}

type UpdatePolicySpec struct {
	// NodeSelector picks the nodes; empty means all.
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`
	Window       Window                `json:"window"`
	// Order lists groups of nodes, run in this order, one node at a time throughout. Empty means one group of all the
	// selected nodes. A selected node in no group isn't updated, and the run lists it as Skipped.
	Order    []OrderGroup  `json:"order,omitempty"`
	Gates    Gates         `json:"gates,omitempty"`
	Kured    *KuredLock    `json:"kured,omitempty"`
	Packages PackageRules  `json:"packages,omitempty"`
	Reboot   RebootPolicy  `json:"reboot,omitempty"`
	Drain    DrainSettings `json:"drain,omitempty"`
	Hooks    []Hook        `json:"hooks,omitempty"`
	// DryRun runs everything but the hooks, cordon, drain, upgrade and reboot, and records what it would have done.
	// Until real runs are built, the controller runs only dry-run policies.
	DryRun bool `json:"dryRun,omitempty"`
	// Suspend stops new runs; a run under way finishes its current node's gates and stops.
	Suspend bool `json:"suspend,omitempty"`
}

type Window struct {
	// Days are three-letter English day names (Mon, Tue, ...); empty means every day.
	Days []string `json:"days,omitempty"`
	// Start and End are HH:MM in TimeZone. No new node starts at or after End; one under way finishes.
	Start    string `json:"start"`
	End      string `json:"end"`
	TimeZone string `json:"timeZone,omitempty"`
}

type OrderGroup struct {
	Name     string                `json:"name,omitempty"`
	Selector *metav1.LabelSelector `json:"selector"`
}

type Gates struct {
	Prometheus *PrometheusGate `json:"prometheus,omitempty"`
	HTTP       []HTTPGate      `json:"http,omitempty"`
	// Settle is how long the gates must pass after a node before the next one starts.
	Settle *metav1.Duration `json:"settle,omitempty"`
	// MaxWait is how long a node's gates may fail before the run stops.
	MaxWait *metav1.Duration `json:"maxWait,omitempty"`
	// MaxStatusAge is how old a node's NodeUpdateStatus may be when its turn comes (default 30m).
	MaxStatusAge *metav1.Duration `json:"maxStatusAge,omitempty"`
}

type PrometheusGate struct {
	// URL is Prometheus's (or Alertmanager-compatible: anything serving /api/v1/alerts).
	URL string `json:"url"`
	// IgnoreAlerts are regular expressions on alertname, matched whole.
	IgnoreAlerts []string `json:"ignoreAlerts,omitempty"`
	// IncludePending counts pending alerts as well as firing ones.
	IncludePending bool `json:"includePending,omitempty"`
}

type HTTPGate struct {
	Name string `json:"name,omitempty"`
	// URL passes on a 2xx answer within 10 seconds.
	URL string `json:"url"`
}

type KuredLock struct {
	// Lock takes kured's lock for each node (a dry run only checks it's free).
	Lock      bool   `json:"lock,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
}

type PackageRules struct {
	// Hold lists packages never upgraded.
	Hold []string `json:"hold,omitempty"`
}

// RebootPolicy is IfRequired (the default), Always or Never.
type RebootPolicy string

const (
	RebootIfRequired RebootPolicy = "IfRequired"
	RebootAlways     RebootPolicy = "Always"
	RebootNever      RebootPolicy = "Never"
)

type DrainSettings struct {
	Timeout            *metav1.Duration `json:"timeout,omitempty"`
	DeleteEmptyDirData bool             `json:"deleteEmptyDirData,omitempty"`
}

type Hook struct {
	Name string `json:"name"`
	// When is Before (after the gates, before the drain) or After (after the node is back).
	When     string                `json:"when"`
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
	Command  []string              `json:"command"`
	Timeout  *metav1.Duration      `json:"timeout,omitempty"`
}

// UpdateRun is one window's run of a policy, made and written by the controller. `kubectl get updateruns` is the
// history.
type UpdateRun struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              UpdateRunSpec   `json:"spec"`
	Status            UpdateRunStatus `json:"status,omitempty"`
}

type UpdateRunSpec struct {
	Policy string `json:"policy"`
	DryRun bool   `json:"dryRun,omitempty"`
	// Resume restarts a Failed run at the node that failed, once its cause is fixed. The controller clears it.
	Resume bool `json:"resume,omitempty"`
}

// RunPhase is the run's: Running, then Succeeded, Failed, Incomplete (the window closed with nodes left), or
// NothingToDo.
type RunPhase string

const (
	RunRunning     RunPhase = "Running"
	RunSucceeded   RunPhase = "Succeeded"
	RunFailed      RunPhase = "Failed"
	RunIncomplete  RunPhase = "Incomplete"
	RunNothingToDo RunPhase = "NothingToDo"
)

// NodePhase is a node's within a run. A dry run goes Waiting, GateBefore, GateAfter, Done; a real one also Hooks,
// Draining, Upgrading, Rebooting and Checking between the gates.
type NodePhase string

const (
	NodeWaiting    NodePhase = "Waiting"
	NodeGateBefore NodePhase = "GateBefore"
	NodeGateAfter  NodePhase = "GateAfter"
	NodeDone       NodePhase = "Done"
	NodeFailed     NodePhase = "Failed"
	NodeSkipped    NodePhase = "Skipped"
)

type UpdateRunStatus struct {
	Phase      RunPhase     `json:"phase,omitempty"`
	Message    string       `json:"message,omitempty"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// WindowEnd is when no new node may start.
	WindowEnd *metav1.Time `json:"windowEnd,omitempty"`
	// UpToDate counts the selected nodes with nothing to do when the run was planned.
	UpToDate int       `json:"upToDate"`
	Nodes    []RunNode `json:"nodes,omitempty"`
}

type RunNode struct {
	Name    string    `json:"name"`
	Group   string    `json:"group,omitempty"`
	Phase   NodePhase `json:"phase"`
	Message string    `json:"message,omitempty"`
	// Packages and Security are the counts the node's status had when its gates passed (or when planned).
	Packages int `json:"packages"`
	Security int `json:"security"`
	// Held lists pending packages the policy holds back.
	Held   []string      `json:"held,omitempty"`
	Kernel *KernelChange `json:"kernel,omitempty"`
	// Reboot is what the run would do: Yes, No, or IfRequired (decided after the upgrade).
	Reboot     string       `json:"reboot,omitempty"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// PhaseSince is when Phase was entered, and SettleSince when the gates after it last started passing.
	PhaseSince  *metav1.Time `json:"phaseSince,omitempty"`
	SettleSince *metav1.Time `json:"settleSince,omitempty"`
	// Steps records what was done, or in a dry run what would have been.
	Steps []Step `json:"steps,omitempty"`
}

type KernelChange struct {
	Package string `json:"package"`
	From    string `json:"from,omitempty"`
	To      string `json:"to"`
}

type Step struct {
	At      metav1.Time `json:"at"`
	Step    string      `json:"step"`
	Message string      `json:"message"`
}
