package controller

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// Metrics are the controller's: each policy's latest run, its nodes by phase, and when its last run finished.
type Metrics struct {
	run      *prometheus.GaugeVec
	nodes    *prometheus.GaugeVec
	finished *prometheus.GaugeVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		run: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "groundskeeper_run_info", Help: "Each policy's latest UpdateRun, 1, with its phase and whether it's a dry run.",
		}, []string{"policy", "run", "phase", "dry_run"}),
		nodes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "groundskeeper_run_nodes", Help: "The nodes in each policy's latest UpdateRun, by phase.",
		}, []string{"policy", "phase"}),
		finished: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "groundskeeper_run_finished_timestamp_seconds", Help: "When each policy's latest finished UpdateRun finished, by its phase.",
		}, []string{"policy", "phase"}),
	}
	reg.MustRegister(m.run, m.nodes, m.finished)
	return m
}

// Observe sets the gauges from the runs: for each policy, its newest run by start time.
func (m *Metrics) Observe(runs []v1alpha1.UpdateRun) {
	latest := map[string]v1alpha1.UpdateRun{}
	finished := map[string]v1alpha1.UpdateRun{}
	for _, r := range runs {
		if r.Status.StartedAt == nil {
			continue
		}
		if l, ok := latest[r.Spec.Policy]; !ok || l.Status.StartedAt.Before(r.Status.StartedAt) {
			latest[r.Spec.Policy] = r
		}
		if r.Status.FinishedAt != nil {
			if f, ok := finished[r.Spec.Policy]; !ok || f.Status.FinishedAt.Before(r.Status.FinishedAt) {
				finished[r.Spec.Policy] = r
			}
		}
	}
	m.run.Reset()
	m.nodes.Reset()
	m.finished.Reset()
	for policy, r := range latest {
		dry := "false"
		if r.Spec.DryRun {
			dry = "true"
		}
		m.run.WithLabelValues(policy, r.Name, string(r.Status.Phase), dry).Set(1)
		for _, n := range r.Status.Nodes {
			m.nodes.WithLabelValues(policy, string(n.Phase)).Inc()
		}
	}
	for policy, r := range finished {
		m.finished.WithLabelValues(policy, string(r.Status.Phase)).Set(float64(r.Status.FinishedAt.Unix()))
	}
}
