package pkgmgr

import (
	"context"
	"regexp"
	"strings"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/host"
)

// Apt lists what `apt-get dist-upgrade` would do, simulated (-s): the packages it would upgrade or newly install, with
// held packages left out, as apt itself leaves them. It writes nothing: no lock (Debug::NoLocking) and no binary cache
// (an empty Dir::Cache::pkgcache), so it works on a read-only mount of the host's root.
type Apt struct{}

func (Apt) Name() string { return "apt" }

var aptArgs = []string{
	"-s", "-q",
	"-o", "Debug::NoLocking=1",
	"-o", "Dir::Cache::pkgcache=",
	"-o", "Dir::Cache::srcpkgcache=",
	"dist-upgrade",
}

func (Apt) Pending(ctx context.Context, h host.Host) (Result, error) {
	o, err := h.Run(ctx, "apt-get", aptArgs...)
	if err != nil {
		return Result{}, err
	}
	if o.Exit != 0 {
		return Result{}, o.Err("apt-get -s dist-upgrade")
	}
	stamps, _ := h.ModTimes("/var/lib/apt/lists/*Release")
	return Result{Manager: "apt", Packages: ParseAptSimulation(o.Stdout), CacheUpdatedAt: newest(stamps)}, nil
}

// An Inst line of apt-get -s: the package, its installed version in brackets unless it's new, then the version it
// would install, its origins (comma-separated, "Debian:13.8/stable, Debian-Security:13/stable-security") and its arch:
//
//	Inst libc6 [2.41-12+deb13u3] (2.41-12+deb13u6 Debian-Security:13/stable-security [arm64])
var aptInst = regexp.MustCompile(`^Inst (\S+) (?:\[([^\]]*)\] )?\((\S+) (.*?) ?\[([^\]]+)\]\)`)

// ParseAptSimulation reads apt-get -s output into the packages it would upgrade or install.
func ParseAptSimulation(out string) []v1alpha1.PendingPackage {
	var pkgs []v1alpha1.PendingPackage
	for _, line := range strings.Split(out, "\n") {
		m := aptInst.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		origin := strings.TrimSpace(m[4])
		pkgs = append(pkgs, v1alpha1.PendingPackage{
			Name:     m[1],
			Arch:     m[5],
			From:     m[2],
			To:       m[3],
			Origin:   origin,
			Security: strings.Contains(strings.ToLower(origin), "security"),
		})
	}
	sortPackages(pkgs)
	return pkgs
}
