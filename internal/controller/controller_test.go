package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWindowAt(t *testing.T) {
	w := v1alpha1.Window{Days: []string{"Tue", "thursday"}, Start: "10:30", End: "16:00", TimeZone: "Europe/Berlin"}
	cases := []struct {
		now  string
		open bool
	}{
		{"2026-12-22T09:29:59Z", false}, // Tue 10:29:59 CET
		{"2026-12-22T09:30:00Z", true},  // Tue 10:30 CET
		{"2026-12-22T14:59:59Z", true},  // Tue 15:59:59
		{"2026-12-22T15:00:00Z", false}, // Tue 16:00: end is exclusive
		{"2026-12-23T10:00:00Z", false}, // Wed
		{"2026-12-24T10:00:00Z", true},  // Thursday, spelled out
		{"2026-07-07T08:30:00Z", true},  // Tue 10:30 CEST: local hours across daylight saving
		{"2026-07-07T08:29:00Z", false},
	}
	for _, c := range cases {
		start, end, open, err := WindowAt(w, mustTime(t, c.now))
		if err != nil {
			t.Fatal(err)
		}
		if open != c.open {
			t.Errorf("%s: open %v, want %v", c.now, open, c.open)
		}
		if open && end.Sub(start) != 5*time.Hour+30*time.Minute {
			t.Errorf("%s: window %s to %s", c.now, start, end)
		}
	}
	start, _, _, _ := WindowAt(w, mustTime(t, "2026-12-22T14:00:00Z"))
	if got := RunName("weekly", start); got != "weekly-20261222" {
		t.Errorf("RunName: %s", got)
	}
	for _, bad := range []v1alpha1.Window{
		{Start: "16:00", End: "10:30"}, {Start: "10:30", End: "25:00"}, {Days: []string{"Funday"}, Start: "1:00", End: "2:00"},
		{Start: "10:30", End: "16:00", TimeZone: "Mars/Olympus"},
	} {
		if _, _, _, err := WindowAt(bad, time.Now()); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}

func TestKuredLockHolders(t *testing.T) {
	now := mustTime(t, "2026-12-23T15:00:00Z")
	cases := []struct {
		ann  string
		want string
	}{
		{"", ""},
		{`{"nodeID":"node-c","metadata":{"unschedulable":false},"created":"2026-12-23T14:00:00Z","TTL":0}`, "node-c"},
		{`{"nodeID":"","created":"0001-01-01T00:00:00Z","TTL":0}`, ""},
		// TTL in nanoseconds, as Go's time.Duration marshals: one hour, taken two hours ago, so expired.
		{`{"nodeID":"node-c","created":"2026-12-23T13:00:00Z","TTL":3600000000000}`, ""},
		{`{"nodeID":"node-c","created":"2026-12-23T14:30:00Z","TTL":3600000000000}`, "node-c"},
		{`{"maxOwners":2,"locks":[{"nodeID":"node-a","created":"2026-12-23T14:00:00Z","TTL":0},{"nodeID":"node-b","created":"2026-12-23T14:00:00Z","TTL":0}]}`, "node-a,node-b"},
		{`{"maxOwners":2,"locks":[]}`, ""},
	}
	for _, c := range cases {
		got, err := KuredLockHolders(c.ann, now)
		if err != nil {
			t.Fatalf("%s: %v", c.ann, err)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s: holders %v, want %q", c.ann, got, c.want)
		}
	}
	if _, err := KuredLockHolders("not json", now); err == nil {
		t.Error("garbage: no error")
	}
}

func TestAlertReasons(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/alerts" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"status":"success","data":{"alerts":[
			{"labels":{"alertname":"Watchdog"},"state":"firing"},
			{"labels":{"alertname":"ErrorBudgetExhausted","slo":"a"},"state":"firing"},
			{"labels":{"alertname":"KubePodCrashLooping","pod":"x"},"state":"firing"},
			{"labels":{"alertname":"KubePodCrashLooping","pod":"y"},"state":"pending"},
			{"labels":{"alertname":"NodeMemoryPressure"},"state":"pending"}]}}`)
	}))
	defer srv.Close()
	g := v1alpha1.PrometheusGate{URL: srv.URL + "/", IgnoreAlerts: []string{"Watchdog", "ErrorBudget.*"}}
	got, err := AlertReasons(context.Background(), srv.Client(), g)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "; ") != "alert KubePodCrashLooping firing" {
		t.Errorf("firing only: %v", got)
	}
	g.IncludePending = true
	got, _ = AlertReasons(context.Background(), srv.Client(), g)
	if strings.Join(got, "; ") != "alert KubePodCrashLooping firing (2); alert NodeMemoryPressure pending" {
		t.Errorf("with pending: %v", got)
	}
	// Ignore patterns match the whole name: "Watch" doesn't ignore Watchdog.
	g = v1alpha1.PrometheusGate{URL: srv.URL, IgnoreAlerts: []string{"Watch", "ErrorBudget.*", "KubePod.*"}}
	got, _ = AlertReasons(context.Background(), srv.Client(), g)
	if strings.Join(got, "; ") != "alert Watchdog firing" {
		t.Errorf("anchored: %v", got)
	}
	if _, err := AlertReasons(context.Background(), srv.Client(), v1alpha1.PrometheusGate{URL: srv.URL + "/nope"}); err == nil {
		t.Error("a 404: no error")
	}
}

func node(name string, lbls map[string]string, ready bool) corev1.Node {
	st := corev1.ConditionTrue
	if !ready {
		st = corev1.ConditionFalse
	}
	return corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: lbls},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}}},
	}
}

func status(now time.Time, pkgs ...string) v1alpha1.NodeUpdateStatusStatus {
	t := metav1.NewTime(now.Add(-5 * time.Minute))
	st := v1alpha1.NodeUpdateStatusStatus{PackageManager: "apt", CheckedAt: &t}
	for _, p := range pkgs {
		st.Packages = append(st.Packages, v1alpha1.PendingPackage{Name: p, From: "1", To: "2", Security: strings.HasPrefix(p, "lib")})
	}
	st.Pending = len(st.Packages)
	return st
}

var cp = map[string]string{"node-role.kubernetes.io/control-plane": "true"}

func policy() v1alpha1.UpdatePolicySpec {
	return v1alpha1.UpdatePolicySpec{
		DryRun: true,
		Window: v1alpha1.Window{Start: "10:00", End: "16:00"},
		Order: []v1alpha1.OrderGroup{
			{Name: "workers", Selector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "node-role.kubernetes.io/control-plane", Operator: metav1.LabelSelectorOpDoesNotExist}}}},
			{Name: "servers", Selector: &metav1.LabelSelector{MatchLabels: cp}},
		},
		Gates:    v1alpha1.Gates{Settle: &metav1.Duration{Duration: 5 * time.Minute}, MaxWait: &metav1.Duration{Duration: time.Hour}},
		Kured:    &v1alpha1.KuredLock{Lock: true},
		Packages: v1alpha1.PackageRules{Hold: []string{"rpi-eeprom"}},
		Hooks: []v1alpha1.Hook{
			{Name: "etcd-snapshot", When: "Before", Selector: &metav1.LabelSelector{MatchLabels: cp}, Command: []string{"k3s", "etcd-snapshot", "save"}},
			{Name: "memory-cgroup", When: "After", Command: []string{"grep", "-qw", "memory", "/sys/fs/cgroup/cgroup.controllers"}},
		},
	}
}

func TestPlan(t *testing.T) {
	now := mustTime(t, "2026-12-22T15:00:00Z")
	nodes := []corev1.Node{
		node("s1", cp, true), node("w2", nil, true), node("w1", nil, true), node("w3", nil, true),
		node("w4", nil, true), node("w5", nil, true),
	}
	statuses := map[string]v1alpha1.NodeUpdateStatusStatus{
		"s1": status(now, "linux-image-rpi-v8", "libc6"),
		"w1": status(now, "curl"),
		"w2": status(now),               // up to date
		"w3": status(now, "rpi-eeprom"), // only a held package: up to date
		"w4": func() v1alpha1.NodeUpdateStatusStatus { s := status(now); s.Error = "boom"; return s }(),
		// w5 has no status
	}
	plan, upToDate, err := Plan(policy(), nodes, statuses)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range plan {
		got = append(got, n.Group+"/"+n.Name+"/"+n.Reboot)
	}
	if want := "workers/w1/IfRequired workers/w4/ workers/w5/ servers/s1/Yes"; strings.Join(got, " ") != want {
		t.Errorf("plan %v, want %s", got, want)
	}
	if upToDate != 2 {
		t.Errorf("upToDate %d, want 2", upToDate)
	}
	if k := plan[3].Kernel; k == nil || k.Package != "linux-image-rpi-v8" || plan[3].Security != 1 || plan[3].Packages != 2 {
		t.Errorf("s1: %+v", plan[3])
	}

	// A node in no group is Skipped; a reboot-required node with nothing pending is still in the plan.
	p := policy()
	p.Order = p.Order[1:]
	st := status(now)
	st.RebootRequired = true
	plan, _, _ = Plan(p, []corev1.Node{node("s1", cp, true), node("w1", nil, true)}, map[string]v1alpha1.NodeUpdateStatusStatus{"s1": st, "w1": status(now, "curl")})
	if len(plan) != 2 || plan[0].Name != "s1" || plan[0].Reboot != "Yes" || plan[1].Phase != v1alpha1.NodeSkipped {
		t.Errorf("skipped/reboot: %+v", plan)
	}
}

func TestPreviewDrain(t *testing.T) {
	isTrue := true
	owned := func(kind string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{Kind: kind, Name: "x", Controller: &isTrue}}
	}
	pods := []corev1.Pod{
		{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "ds", OwnerReferences: owned("DaemonSet")}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "static", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "x"}}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "done", OwnerReferences: owned("Job")}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "web", Labels: map[string]string{"app": "web"}, OwnerReferences: owned("ReplicaSet")}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "bare"}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "cache", OwnerReferences: owned("StatefulSet")},
			Spec: corev1.PodSpec{Volumes: []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}}},
	}
	pdbs := []policyv1.PodDisruptionBudget{
		{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "web"}, Spec: policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "everything"}, Spec: policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{}}},
	}
	d := PreviewDrain(pods, pdbs, false)
	if strings.Join(d.Evict, ",") != "a/bare,a/web,b/cache" {
		t.Errorf("evict %v", d.Evict)
	}
	want := "a/bare has no controller, so it wouldn't come back|a/web: PodDisruptionBudget web allows no disruption now|b/cache has emptyDir data (drain.deleteEmptyDirData is false)"
	if strings.Join(d.Problems, "|") != want {
		t.Errorf("problems %q", d.Problems)
	}
	pdbs[0].Status.DisruptionsAllowed = 1
	if d := PreviewDrain(pods, pdbs, true); len(d.Problems) != 1 {
		t.Errorf("with a disruption allowed and emptyDir data allowed: %q", d.Problems)
	}
}
