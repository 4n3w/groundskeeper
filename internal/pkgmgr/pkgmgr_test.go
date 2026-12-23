package pkgmgr

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/host"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func find(pkgs []v1alpha1.PendingPackage, name string) *v1alpha1.PendingPackage {
	for i := range pkgs {
		if pkgs[i].Name == name {
			return &pkgs[i]
		}
	}
	return nil
}

// testdata/apt-dist-upgrade.txt: apt-get -s dist-upgrade on debian:trixie-20260610 after apt-get update, 2026-12-23.
func TestParseAptSimulation(t *testing.T) {
	pkgs := ParseAptSimulation(read(t, "apt-dist-upgrade.txt"))
	if len(pkgs) != 30 {
		t.Errorf("got %d packages, want 30 (the Inst lines)", len(pkgs))
	}
	libc := find(pkgs, "libc6")
	want := v1alpha1.PendingPackage{Name: "libc6", Arch: "arm64", From: "2.41-12+deb13u3", To: "2.41-12+deb13u6",
		Origin: "Debian-Security:13/stable-security", Security: true}
	if libc == nil || *libc != want {
		t.Errorf("libc6: got %+v, want %+v", libc, want)
	}
	bash := find(pkgs, "bash")
	if bash == nil || bash.Security || bash.From != "5.2.37-2+b9" || bash.To != "5.2.37-2+b10" {
		t.Errorf("bash: got %+v, want 5.2.37-2+b9 → 5.2.37-2+b10, not security", bash)
	}
	var security int
	for _, p := range pkgs {
		if p.Security {
			security++
		}
		if p.Name == "" || p.To == "" || p.Arch == "" {
			t.Errorf("incomplete: %+v", p)
		}
	}
	if security == 0 || security == len(pkgs) {
		t.Errorf("%d of %d flagged security: expected some, not all", security, len(pkgs))
	}
}

func TestParseAptSimulationEdgeCases(t *testing.T) {
	out := strings.Join([]string{
		"Reading package lists...",
		"Inst newpkg (1.0-1 Debian:13.8/stable [arm64])", // a new dependency: no installed version
		"Inst libssl3t64 [3.5.1-1] (3.5.4-1~deb13u1 Debian:13.8/stable, Debian-Security:13/stable-security [arm64])",
		"Conf libssl3t64 (3.5.4-1~deb13u1 Debian:13.8/stable, Debian-Security:13/stable-security [arm64])",
		"Remv oldpkg [0.9]",
	}, "\n")
	pkgs := ParseAptSimulation(out)
	if len(pkgs) != 2 {
		t.Fatalf("got %d packages, want 2: %+v", len(pkgs), pkgs)
	}
	if p := find(pkgs, "newpkg"); p == nil || p.From != "" || p.To != "1.0-1" || p.Security {
		t.Errorf("newpkg: %+v", p)
	}
	if p := find(pkgs, "libssl3t64"); p == nil || !p.Security || p.Origin != "Debian:13.8/stable, Debian-Security:13/stable-security" {
		t.Errorf("libssl3t64, from two origins one of them security: %+v", p)
	}
}

// testdata/dnf5-*: dnf5 on fedora:44, 2026-12-23; rpm-installed.txt the installed versions of the same packages.
func TestParseDnf(t *testing.T) {
	pkgs := ParseDnfList(read(t, "dnf5-list-upgrades.txt"))
	if len(pkgs) != 41 {
		t.Errorf("got %d packages, want 41 (the list's lines less its header)", len(pkgs))
	}
	curl := find(pkgs, "curl")
	if curl == nil || curl.Arch != "aarch64" || curl.To != "8.18.0-17.fc44" || curl.Origin != "updates" {
		t.Errorf("curl: %+v", curl)
	}
	sec, err := ParseDnf5Advisories(read(t, "dnf5-advisories-security.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !sec[nameArch{"curl", "aarch64"}] || !sec[nameArch{"dnf5", "aarch64"}] {
		t.Errorf("curl and dnf5 have security advisories: %v", sec)
	}
	installed := ParseRpmVersions(read(t, "rpm-installed.txt"))
	if got := installed["curl.aarch64"]; got != "8.18.0-14.fc44" {
		t.Errorf("curl installed: got %q, want 8.18.0-14.fc44 (epoch 0 dropped)", got)
	}
}

func TestNevraNameArch(t *testing.T) {
	for nevra, want := range map[string]nameArch{
		"curl-8.18.0-17.fc44.aarch64":                  {"curl", "aarch64"},
		"bind-libs-32:9.18.51-12.fc45.aarch64":         {"bind-libs", "aarch64"},
		"kernel-16k-core-7.3.9-400.asahi.fc45.aarch64": {"kernel-16k-core", "aarch64"},
	} {
		if got, ok := nevraNameArch(nevra); !ok || got != want {
			t.Errorf("%s: got %v, want %v", nevra, got, want)
		}
	}
	if _, ok := nevraNameArch("nodots"); ok {
		t.Error("nodots: want not ok")
	}
}

func TestParseDnf4Advisories(t *testing.T) {
	got := ParseDnf4Advisories("FEDORA-2026-3ba6e77d46 Moderate/Sec.  curl-8.18.0-17.fc44.aarch64\n")
	if !got[nameArch{"curl", "aarch64"}] {
		t.Errorf("got %v", got)
	}
}

// fakeHost answers Run from a table, keyed by the command line.
type fakeHost struct {
	files map[string]bool
	out   map[string]string
}

func (f fakeHost) Run(_ context.Context, name string, args ...string) (host.Output, error) {
	key := name + " " + strings.Join(args, " ")
	for prefix, out := range f.out {
		if strings.HasPrefix(key, prefix) {
			return host.Output{Stdout: out}, nil
		}
	}
	return host.Output{Stderr: "E: not in the fake\n", Exit: 1}, nil
}
func (f fakeHost) Exists(p string) bool             { return f.files[p] }
func (f fakeHost) ModTimes(string) ([]int64, error) { return []int64{1798000000, 1797000000}, nil }

func TestDnfPending(t *testing.T) {
	h := fakeHost{
		files: map[string]bool{"/usr/bin/dnf5": true},
		out: map[string]string{
			"dnf5 -C -q --setopt=build_cache=false --setopt=logdir=/tmp list --upgrades":                 read(t, "dnf5-list-upgrades.txt"),
			"dnf5 -C -q --setopt=build_cache=false --setopt=logdir=/tmp advisory list --security --json": read(t, "dnf5-advisories-security.json"),
			"rpm -q --qf": read(t, "rpm-installed.txt"),
		},
	}
	m, err := Detect(h)
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Pending(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	curl := find(res.Packages, "curl")
	if curl == nil || !curl.Security || curl.From != "8.18.0-14.fc44" || curl.To != "8.18.0-17.fc44" {
		t.Errorf("curl: %+v", curl)
	}
	if res.Security() == 0 || res.Security() == len(res.Packages) {
		t.Errorf("%d of %d security: expected some, not all", res.Security(), len(res.Packages))
	}
	if res.CacheUpdatedAt.Unix() != 1798000000 {
		t.Errorf("cache time: got %v, want the newest", res.CacheUpdatedAt)
	}
}

func TestDetect(t *testing.T) {
	if _, err := Detect(fakeHost{files: map[string]bool{}}); err == nil {
		t.Error("no package manager: want an error")
	}
	m, _ := Detect(fakeHost{files: map[string]bool{"/usr/bin/apt-get": true, "/usr/bin/dnf": true}})
	if m.Name() != "apt" {
		t.Errorf("apt and dnf both there: got %s, want apt", m.Name())
	}
}
