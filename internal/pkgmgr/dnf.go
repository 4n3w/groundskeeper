package pkgmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/host"
)

// Dnf lists what dnf would upgrade, from its cache only (-C, so it never fetches), flags the packages named in a
// security advisory, and asks rpm for each one's installed version. dnf5 and dnf 4 both work: they share the list's
// format, and differ in how they list advisories.
type Dnf struct {
	Binary string // dnf5 or dnf
}

func (Dnf) Name() string { return "dnf" }

type nameArch struct{ name, arch string }

// args puts the options every dnf call gets before its own. dnf5 would write its solver cache next to the metadata
// and its log in /var/log, both read-only here: build_cache=false skips the one, logdir moves the other to the
// agent's scratch /tmp.
func (d Dnf) args(args ...string) []string {
	base := []string{"-C", "-q"}
	if d.Binary == "dnf5" {
		base = append(base, "--setopt=build_cache=false", "--setopt=logdir=/tmp")
	}
	return append(base, args...)
}

func (d Dnf) Pending(ctx context.Context, h host.Host) (Result, error) {
	o, err := h.Run(ctx, d.Binary, d.args("list", "--upgrades")...)
	if err != nil {
		return Result{}, err
	}
	// dnf 4 exits 1 with an empty cache (dnf makecache fills it); dnf5 exits 0 with nothing to list.
	if o.Exit != 0 {
		return Result{}, o.Err(d.Binary + " -C list --upgrades")
	}
	pkgs := ParseDnfList(o.Stdout)

	security, err := d.securityNames(ctx, h)
	if err != nil {
		return Result{}, err
	}
	var names []string
	for i := range pkgs {
		if security[nameArch{pkgs[i].Name, pkgs[i].Arch}] {
			pkgs[i].Security = true
		}
		names = append(names, pkgs[i].Name+"."+pkgs[i].Arch)
	}
	if len(names) > 0 {
		args := append([]string{"-q", "--qf", `%{NAME}.%{ARCH} %{EPOCHNUM}:%{VERSION}-%{RELEASE}\n`}, names...)
		o, err := h.Run(ctx, "rpm", args...) // exits non-zero if one isn't installed (a new dependency)
		if err != nil {
			return Result{}, err
		}
		installed := ParseRpmVersions(o.Stdout)
		for i := range pkgs {
			pkgs[i].From = installed[pkgs[i].Name+"."+pkgs[i].Arch]
		}
	}
	stamps, _ := h.ModTimes("/var/cache/libdnf5/*/repodata/repomd.xml")
	old, _ := h.ModTimes("/var/cache/dnf/*/repodata/repomd.xml")
	return Result{Manager: "dnf", Packages: pkgs, CacheUpdatedAt: newest(append(stamps, old...))}, nil
}

func (d Dnf) securityNames(ctx context.Context, h host.Host) (map[nameArch]bool, error) {
	if d.Binary == "dnf5" {
		o, err := h.Run(ctx, "dnf5", d.args("advisory", "list", "--security", "--json")...)
		if err != nil {
			return nil, err
		}
		if o.Exit != 0 {
			return nil, o.Err("dnf5 -C advisory list --security")
		}
		return ParseDnf5Advisories(o.Stdout)
	}
	o, err := h.Run(ctx, "dnf", d.args("updateinfo", "list", "--security")...)
	if err != nil {
		return nil, err
	}
	if o.Exit != 0 {
		return nil, o.Err("dnf -C updateinfo list --security")
	}
	return ParseDnf4Advisories(o.Stdout), nil
}

// ParseDnfList reads `dnf list --upgrades`: a header line, then "name.arch version repository" per package.
func ParseDnfList(out string) []v1alpha1.PendingPackage {
	var pkgs []v1alpha1.PendingPackage
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || !strings.Contains(f[0], ".") {
			continue
		}
		i := strings.LastIndex(f[0], ".")
		pkgs = append(pkgs, v1alpha1.PendingPackage{Name: f[0][:i], Arch: f[0][i+1:], To: f[1], Origin: f[2]})
	}
	sortPackages(pkgs)
	return pkgs
}

// ParseRpmVersions reads "name.arch epoch:version-release" lines into installed versions, without a zero epoch, as
// dnf's list shows them.
func ParseRpmVersions(out string) map[string]string {
	v := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		v[f[0]] = strings.TrimPrefix(f[1], "0:")
	}
	return v
}

// ParseDnf5Advisories reads `dnf5 advisory list --security --json`: one entry per advisory and package, its nevra
// ("curl-8.18.0-17.fc44.aarch64").
func ParseDnf5Advisories(out string) (map[nameArch]bool, error) {
	var advisories []struct {
		Nevra string `json:"nevra"`
	}
	if strings.TrimSpace(out) == "" {
		return map[nameArch]bool{}, nil
	}
	if err := json.Unmarshal([]byte(out), &advisories); err != nil {
		return nil, fmt.Errorf("dnf5 advisory list: %w", err)
	}
	names := map[nameArch]bool{}
	for _, a := range advisories {
		if na, ok := nevraNameArch(a.Nevra); ok {
			names[na] = true
		}
	}
	return names, nil
}

// ParseDnf4Advisories reads `dnf updateinfo list --security`: "FEDORA-2026-... Important/Sec. curl-8.18.0-17.fc44.aarch64".
func ParseDnf4Advisories(out string) map[nameArch]bool {
	names := map[nameArch]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		if na, ok := nevraNameArch(f[len(f)-1]); ok {
			names[na] = true
		}
	}
	return names
}

// nevraNameArch splits "bind-libs-32:9.18.51-12.fc45.aarch64" into ("bind-libs", "aarch64").
func nevraNameArch(nevra string) (nameArch, bool) {
	i := strings.LastIndex(nevra, ".")
	if i < 0 {
		return nameArch{}, false
	}
	rest, arch := nevra[:i], nevra[i+1:]
	for range 2 { // drop "-release", then "-[epoch:]version"
		j := strings.LastIndex(rest, "-")
		if j < 0 {
			return nameArch{}, false
		}
		rest = rest[:j]
	}
	return nameArch{rest, arch}, true
}
