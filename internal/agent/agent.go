// Package agent is what runs on each node: it checks what the node has pending, on a schedule, and reports it as the
// node's NodeUpdateStatus and as Prometheus metrics. It changes nothing on the node.
package agent

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/host"
	"github.com/4n3w/groundskeeper/internal/pkgmgr"
	"github.com/4n3w/groundskeeper/internal/reboot"
)

type Config struct {
	Host        host.Host
	RebootFlags []string
	Interval    time.Duration
	Timeout     time.Duration
	// Report receives each check's status: the Kubernetes writer, the metrics, or both.
	Report []func(context.Context, v1alpha1.NodeUpdateStatusStatus) error
	Log    *slog.Logger
}

// Check runs one check. On error the returned status carries it in Error, with what could be found anyway.
func Check(ctx context.Context, cfg Config) v1alpha1.NodeUpdateStatusStatus {
	now := metav1.Now()
	st := v1alpha1.NodeUpdateStatusStatus{CheckedAt: &now, BootID: bootID(), Kernel: kernelRelease()}
	var errs []string

	mgr, err := pkgmgr.Detect(cfg.Host)
	if err != nil {
		errs = append(errs, err.Error())
	} else {
		st.PackageManager = mgr.Name()
		res, err := mgr.Pending(ctx, cfg.Host)
		if err != nil {
			errs = append(errs, err.Error())
		} else {
			st.Packages = res.Packages
			st.Pending = len(res.Packages)
			st.SecurityPending = res.Security()
			if !res.CacheUpdatedAt.IsZero() {
				t := metav1.NewTime(res.CacheUpdatedAt)
				st.CacheUpdatedAt = &t
			}
		}
	}

	reasons, err := reboot.Check(ctx, cfg.Host, cfg.RebootFlags, st.Kernel)
	if err != nil {
		errs = append(errs, err.Error())
	}
	st.RebootRequired = len(reasons) > 0
	st.RebootReasons = reasons
	st.Error = strings.Join(errs, "; ")
	return st
}

// keepLastGood carries the last good check's packages into a failed one, so a failure reports its error without
// making the node look up to date.
func keepLastGood(st, last v1alpha1.NodeUpdateStatusStatus) v1alpha1.NodeUpdateStatusStatus {
	if st.Error == "" || last.CheckedAt == nil {
		return st
	}
	if st.PackageManager == "" {
		st.PackageManager = last.PackageManager
	}
	if st.Pending == 0 && st.Packages == nil {
		st.Packages, st.Pending, st.SecurityPending, st.CacheUpdatedAt = last.Packages, last.Pending, last.SecurityPending, last.CacheUpdatedAt
	}
	return st
}

// Run checks at once, then every Interval, until ctx ends.
func Run(ctx context.Context, cfg Config) {
	var last v1alpha1.NodeUpdateStatusStatus
	for {
		cctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		start := time.Now()
		st := keepLastGood(Check(cctx, cfg), last)
		cancel()
		if st.Error == "" {
			last = st
		}
		attrs := []any{"pending", st.Pending, "security", st.SecurityPending, "rebootRequired", st.RebootRequired,
			"took", time.Since(start).Round(time.Millisecond).String()}
		if st.Error != "" {
			cfg.Log.Warn("check failed", append(attrs, "error", st.Error)...)
		} else {
			cfg.Log.Info("checked", attrs...)
		}
		for _, report := range cfg.Report {
			if err := report(ctx, st); err != nil {
				cfg.Log.Warn("report failed", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(cfg.Interval):
		}
	}
}

// bootID is the running boot's ID. The kernel's, so the same in the container as on the host.
func bootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// kernelRelease is uname -r: the host's, since a container shares its kernel.
func kernelRelease() string {
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return ""
	}
	var b strings.Builder
	for _, c := range u.Release {
		if c == 0 {
			break
		}
		b.WriteByte(byte(c))
	}
	return b.String()
}
