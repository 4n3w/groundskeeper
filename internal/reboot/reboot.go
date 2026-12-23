// Package reboot works out whether a node needs a reboot to run what's installed.
package reboot

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/4n3w/groundskeeper/internal/host"
)

// Check looks for:
//   - flag files: Debian's /run/reboot-required by default, which its kernel and a few other packages write, or any
//     other a site uses (kured's sentinel, say);
//   - on rpm hosts, a kernel installed after the running one: Fedora writes no flag. The newest kernel is the one
//     installed last, as dnf's own needs-restarting reads it.
//
// running is the kernel release (uname -r). It returns the reasons a reboot is needed, none when it isn't.
func Check(ctx context.Context, h host.Host, flags []string, running string) ([]string, error) {
	var reasons []string
	for _, f := range flags {
		if h.Exists(f) {
			reasons = append(reasons, f+" exists")
		}
	}
	if h.Exists("/usr/bin/rpm") && !h.Exists("/usr/bin/dpkg") {
		o, err := h.Run(ctx, "rpm", "-q", "--whatprovides", "kernel", "--qf", `%{INSTALLTIME} %{VERSION}-%{RELEASE}.%{ARCH}\n`)
		if err != nil {
			return reasons, err
		}
		if o.Exit == 0 { // non-zero: no kernel package, as in a container image
			if newest := NewestKernel(o.Stdout); newest != "" && newest != KernelVersion(running) {
				reasons = append(reasons, fmt.Sprintf("kernel %s installed, %s running", newest, running))
			}
		}
	}
	return reasons, nil
}

// NewestKernel picks the last-installed kernel from "installtime version-release.arch" lines.
func NewestKernel(out string) string {
	type k struct {
		at  int64
		ver string
	}
	var ks []k
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		at, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		ks = append(ks, k{at, f[1]})
	}
	if len(ks) == 0 {
		return ""
	}
	sort.SliceStable(ks, func(i, j int) bool { return ks[i].at > ks[j].at })
	return ks[0].ver
}

// KernelVersion drops what uname -r adds to the package's version-release.arch: Fedora Asahi's "+16k".
func KernelVersion(release string) string {
	if i := strings.Index(release, "+"); i >= 0 {
		return release[:i]
	}
	return release
}
