// Package pkgmgr asks a node's package manager what it would upgrade, from its cache only: it never fetches, installs
// or locks anything. The node's own timers (apt-daily, dnf-makecache) keep the cache fresh; Result.CacheUpdatedAt says
// how fresh.
package pkgmgr

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/host"
)

type Result struct {
	Manager        string
	Packages       []v1alpha1.PendingPackage
	CacheUpdatedAt time.Time
}

// Security counts the packages flagged as security updates.
func (r Result) Security() int {
	n := 0
	for _, p := range r.Packages {
		if p.Security {
			n++
		}
	}
	return n
}

// Manager is one package manager's way of listing what's pending.
type Manager interface {
	Name() string
	Pending(ctx context.Context, h host.Host) (Result, error)
}

// Detect picks the host's package manager: apt where apt-get is installed, dnf where dnf5 or dnf is.
func Detect(h host.Host) (Manager, error) {
	switch {
	case h.Exists("/usr/bin/apt-get"):
		return Apt{}, nil
	case h.Exists("/usr/bin/dnf5"):
		return Dnf{Binary: "dnf5"}, nil
	case h.Exists("/usr/bin/dnf"):
		return Dnf{Binary: "dnf"}, nil
	}
	return nil, fmt.Errorf("no supported package manager (apt-get, dnf5 or dnf) in the host's root")
}

func newest(times []int64) time.Time {
	if len(times) == 0 {
		return time.Time{}
	}
	return time.Unix(slices.Max(times), 0)
}

func sortPackages(p []v1alpha1.PendingPackage) {
	slices.SortFunc(p, func(a, b v1alpha1.PendingPackage) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}
			return 1
		}
		if a.Arch < b.Arch {
			return -1
		} else if a.Arch > b.Arch {
			return 1
		}
		return 0
	})
}
