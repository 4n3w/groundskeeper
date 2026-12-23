package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// AlertReasons asks Prometheus (or anything serving its /api/v1/alerts) for the alerts firing, and pending with
// includePending, and returns one reason per alertname the policy doesn't ignore.
func AlertReasons(ctx context.Context, c *http.Client, g v1alpha1.PrometheusGate) ([]string, error) {
	var ignore []*regexp.Regexp
	for _, re := range g.IgnoreAlerts {
		r, err := regexp.Compile("^(?:" + re + ")$")
		if err != nil {
			return nil, fmt.Errorf("gates.prometheus.ignoreAlerts %q: %w", re, err)
		}
		ignore = append(ignore, r)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.URL, "/")+"/api/v1/alerts", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: %s", req.URL, resp.Status)
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			Alerts []struct {
				Labels map[string]string `json:"labels"`
				State  string            `json:"state"`
			} `json:"alerts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s: %w", req.URL, err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("%s: status %q", req.URL, body.Status)
	}
	count := map[string]int{}
	state := map[string]string{}
	for _, a := range body.Data.Alerts {
		if a.State != "firing" && !(g.IncludePending && a.State == "pending") {
			continue
		}
		name := a.Labels["alertname"]
		if ignored(name, ignore) {
			continue
		}
		count[name]++
		if state[name] != "firing" {
			state[name] = a.State
		}
	}
	var reasons []string
	for name, n := range count {
		r := fmt.Sprintf("alert %s %s", name, state[name])
		if n > 1 {
			r += fmt.Sprintf(" (%d)", n)
		}
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	return reasons, nil
}

func ignored(name string, ignore []*regexp.Regexp) bool {
	for _, r := range ignore {
		if r.MatchString(name) {
			return true
		}
	}
	return false
}

// HTTPReason checks one HTTP gate: "" when it answers 2xx, else why not.
func HTTPReason(ctx context.Context, c *http.Client, g v1alpha1.HTTPGate) string {
	name := g.Name
	if name == "" {
		name = g.URL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.URL, nil)
	if err != nil {
		return fmt.Sprintf("check %s: %v", name, err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Sprintf("check %s: %v", name, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Sprintf("check %s: %s", name, resp.Status)
	}
	return ""
}

// NodeReasons are the gate's own checks on the cluster: every node Ready, and none cordoned.
func NodeReasons(nodes []corev1.Node) []string {
	var reasons []string
	for _, n := range nodes {
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady {
				ready = c.Status == corev1.ConditionTrue
			}
		}
		if !ready {
			reasons = append(reasons, "node "+n.Name+" not Ready")
		}
		if n.Spec.Unschedulable {
			reasons = append(reasons, "node "+n.Name+" cordoned")
		}
	}
	sort.Strings(reasons)
	return reasons
}
