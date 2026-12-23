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
