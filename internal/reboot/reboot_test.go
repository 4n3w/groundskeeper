package reboot

import (
	"context"
	"strings"
	"testing"

	"github.com/4n3w/groundskeeper/internal/host"
)

type fakeHost struct {
	files  map[string]bool
	rpmOut string
}

func (f fakeHost) Run(_ context.Context, name string, args ...string) (host.Output, error) {
	if name == "rpm" && strings.Contains(strings.Join(args, " "), "--whatprovides kernel") {
		return host.Output{Stdout: f.rpmOut}, nil
	}
	return host.Output{Exit: 1}, nil
}
func (f fakeHost) Exists(p string) bool             { return f.files[p] }
func (f fakeHost) ModTimes(string) ([]int64, error) { return nil, nil }

// Two kernels as Fedora Asahi lists them, the newer installed last.
const kernels = "1796000000 7.3.4-400.asahi.fc45.aarch64\n1798000000 7.3.9-400.asahi.fc45.aarch64\n"

func TestCheck(t *testing.T) {
	ctx := context.Background()
	rpmHost := map[string]bool{"/usr/bin/rpm": true}
	for _, tc := range []struct {
		name    string
		h       fakeHost
		running string
		want    int
	}{
		{"Debian, no flag", fakeHost{files: map[string]bool{"/usr/bin/dpkg": true}}, "6.12.119+rpt-rpi-2712", 0},
		{"Debian, flag", fakeHost{files: map[string]bool{"/usr/bin/dpkg": true, "/run/reboot-required": true}}, "6.12.119", 1},
		{"Fedora, newest running (+16k dropped)", fakeHost{files: rpmHost, rpmOut: kernels}, "7.3.9-400.asahi.fc45.aarch64+16k", 0},
		{"Fedora, newer installed", fakeHost{files: rpmHost, rpmOut: kernels}, "7.3.4-400.asahi.fc45.aarch64+16k", 1},
		{"Fedora, newer installed and a flag", fakeHost{files: map[string]bool{"/usr/bin/rpm": true, "/run/reboot-required": true}, rpmOut: kernels}, "7.3.4-400.asahi.fc45.aarch64+16k", 2},
		{"rpm on a Debian host is ignored", fakeHost{files: map[string]bool{"/usr/bin/rpm": true, "/usr/bin/dpkg": true}, rpmOut: kernels}, "6.12.119", 0},
	} {
		reasons, err := Check(ctx, tc.h, []string{"/run/reboot-required"}, tc.running)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if len(reasons) != tc.want {
			t.Errorf("%s: got %d reasons %q, want %d", tc.name, len(reasons), reasons, tc.want)
		}
	}
}

func TestNewestKernel(t *testing.T) {
	// Out of order, as rpm may list them: the newest by install time wins, not the last line.
	out := "1798000000 7.3.9-400.asahi.fc45.aarch64\n1796000000 7.3.4-400.asahi.fc45.aarch64\n"
	if got := NewestKernel(out); got != "7.3.9-400.asahi.fc45.aarch64" {
		t.Errorf("got %q", got)
	}
	if got := NewestKernel(""); got != "" {
		t.Errorf("none installed: got %q", got)
	}
}
