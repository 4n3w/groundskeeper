package agent

import (
	"context"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// Metrics are the agent's Prometheus metrics, each labelled with its node, so a scrape of every agent pod gives
// per-node series without relabelling.
type Metrics struct {
	pending, security, reboot, checkedAt, success, cacheAt prometheus.Gauge
	packages                                               *prometheus.GaugeVec
	perPackage                                             bool
}

func NewMetrics(reg prometheus.Registerer, node string, perPackage bool) *Metrics {
	l := prometheus.Labels{"node": node}
	g := func(name, help string) prometheus.Gauge {
		return prometheus.NewGauge(prometheus.GaugeOpts{Name: "groundskeeper_" + name, Help: help, ConstLabels: l})
	}
	m := &Metrics{
		pending:   g("updates_pending", "Packages with a newer version available."),
		security:  g("security_updates_pending", "Of those, the ones from a security repository or named in a security advisory."),
		reboot:    g("reboot_required", "1 when the node needs a reboot to run what's installed."),
		checkedAt: g("last_check_timestamp_seconds", "When the agent last checked."),
		success:   g("last_check_success", "1 when the last check worked, 0 when it failed."),
		cacheAt:   g("package_cache_timestamp_seconds", "When the package manager last fetched its repositories' metadata."),
		packages: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "groundskeeper_package_pending_info", Help: "1 for each package with a newer version available.",
			ConstLabels: l,
		}, []string{"package", "arch", "from", "to", "origin", "security"}),
		perPackage: perPackage,
	}
	reg.MustRegister(m.pending, m.security, m.reboot, m.checkedAt, m.success, m.cacheAt)
	if perPackage {
		reg.MustRegister(m.packages)
	}
	return m
}

// Report updates the metrics from a check. A failed check keeps the last good numbers and sets success to 0.
func (m *Metrics) Report(_ context.Context, st v1alpha1.NodeUpdateStatusStatus) error {
	m.checkedAt.Set(float64(st.CheckedAt.Unix()))
	m.reboot.Set(b2f(st.RebootRequired))
	if st.Error != "" {
		m.success.Set(0)
		return nil
	}
	m.success.Set(1)
	m.pending.Set(float64(st.Pending))
	m.security.Set(float64(st.SecurityPending))
	if st.CacheUpdatedAt != nil {
		m.cacheAt.Set(float64(st.CacheUpdatedAt.Unix()))
	}
	if m.perPackage {
		m.packages.Reset()
		for _, p := range st.Packages {
			m.packages.WithLabelValues(p.Name, p.Arch, p.From, p.To, p.Origin, strconv.FormatBool(p.Security)).Set(1)
		}
	}
	return nil
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
