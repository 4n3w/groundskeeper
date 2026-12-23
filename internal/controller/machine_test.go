package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// sim drives Advance minute by minute, as the controller's loop would, with a gate the test can fail.
type sim struct {
	t   *testing.T
	now time.Time
	p   v1alpha1.UpdatePolicySpec
	run v1alpha1.UpdateRun
	obs Observation
	log []string
}

func newSim(t *testing.T) *sim {
	now := mustTime(t, "2026-12-22T15:00:00Z")
	nodes := []corev1.Node{node("w1", nil, true), node("w2", nil, true), node("s1", cp, true)}
	statuses := map[string]v1alpha1.NodeUpdateStatusStatus{
		"w1": status(now, "curl"), "w2": status(now, "libssl3", "linux-image-rpi-v8"), "s1": status(now, "curl"),
	}
	s := &sim{t: t, now: now, p: policy()}
	plan, _, err := Plan(s.p, nodes, statuses)
	if err != nil {
		t.Fatal(err)
	}
	end := metav1.NewTime(now.Add(6 * time.Hour))
	s.run.Status = v1alpha1.UpdateRunStatus{Phase: v1alpha1.RunRunning, Nodes: plan, WindowEnd: &end}
	s.obs = Observation{Nodes: map[string]corev1.Node{}, Statuses: statuses, Drain: map[string]DrainPreview{}}
	for _, n := range nodes {
		s.obs.Nodes[n.Name] = n
		s.obs.Drain[n.Name] = DrainPreview{Evict: []string{"a/" + n.Name + "-pod"}}
	}
	return s
}

// tick advances one minute, keeping the statuses fresh as the agents would.
func (s *sim) tick() {
	s.now = s.now.Add(time.Minute)
	for k, st := range s.obs.Statuses {
		t := metav1.NewTime(s.now.Add(-time.Minute))
		st.CheckedAt = &t
		s.obs.Statuses[k] = st
	}
	for _, e := range Advance(&s.run, s.p, s.obs, s.now) {
		s.log = append(s.log, e.Reason+": "+e.Message)
	}
}

func (s *sim) phases() string {
	var out []string
	for _, n := range s.run.Status.Nodes {
		out = append(out, n.Name+"="+string(n.Phase))
	}
	return string(s.run.Status.Phase) + " " + strings.Join(out, " ")
}

func TestDryRunGoesNodeByNode(t *testing.T) {
	s := newSim(t)
	s.tick()
	if got := s.phases(); got != "Running w1=GateAfter w2=Waiting s1=Waiting" {
		t.Fatalf("first tick: %s", got)
	}
	// w1 settles for 5 minutes before w2 starts.
	for i := 0; i < 4; i++ {
		s.tick()
	}
	if got := s.phases(); got != "Running w1=GateAfter w2=Waiting s1=Waiting" {
		t.Fatalf("4 minutes in: %s", got)
	}
	s.tick()
	if got := s.phases(); got != "Running w1=Done w2=GateAfter s1=Waiting" {
		t.Fatalf("5 minutes in: %s", got)
	}
	for i := 0; i < 10; i++ {
		s.tick()
	}
	if got := s.phases(); got != "Succeeded w1=Done w2=Done s1=Done" {
		t.Fatalf("at the end: %s\n%s", got, strings.Join(s.log, "\n"))
	}

	steps := func(name string) string {
		for _, n := range s.run.Status.Nodes {
			if n.Name == name {
				var out []string
				for _, st := range n.Steps {
					out = append(out, st.Step+": "+st.Message)
				}
				return strings.Join(out, "\n")
			}
		}
		return ""
	}
	// The servers' hook runs only on s1; the kernel and the reboot show on w2.
	if got := steps("s1"); !strings.Contains(got, "hook etcd-snapshot: would run: k3s etcd-snapshot save") {
		t.Errorf("s1's steps:\n%s", got)
	}
	if got := steps("w1"); strings.Contains(got, "etcd-snapshot") || !strings.Contains(got, "hook memory-cgroup") ||
		!strings.Contains(got, "would cordon and drain: 1 pods to evict (a/w1-pod)") || !strings.Contains(got, "would reboot only if the upgrade asks for one") {
		t.Errorf("w1's steps:\n%s", got)
	}
	if got := steps("w2"); !strings.Contains(got, "would upgrade 2 packages (1 security), the kernel linux-image-rpi-v8 1 → 2") ||
		!strings.Contains(got, "would reboot, and wait") {
		t.Errorf("w2's steps:\n%s", got)
	}
}

func TestGateBeforeWaitsThenFails(t *testing.T) {
	s := newSim(t)
	s.obs.GateReasons = []string{"alert KubePodCrashLooping firing"}
	s.tick()
	if n := s.run.Status.Nodes[0]; n.Phase != v1alpha1.NodeGateBefore || n.Message != "waiting: alert KubePodCrashLooping firing" {
		t.Fatalf("w1: %+v", n)
	}
	for i := 0; i < 59; i++ {
		s.tick()
	}
	if s.run.Status.Phase != v1alpha1.RunRunning {
		t.Fatalf("before maxWait: %s", s.phases())
	}
	s.tick()
	if got := s.phases(); got != "Failed w1=Failed w2=Waiting s1=Waiting" {
		t.Fatalf("at maxWait: %s", got)
	}
	if n := s.run.Status.Nodes[0]; len(n.Steps) != 0 {
		t.Errorf("a node that failed its gates has steps: %+v", n.Steps)
	}
	// One Waiting event, not one a minute.
	waits := 0
	for _, l := range s.log {
		if strings.HasPrefix(l, "Waiting:") {
			waits++
		}
	}
	if waits != 1 {
		t.Errorf("%d Waiting events", waits)
	}

	// Resumed once the alert clears, it carries on from w1.
	s.obs.GateReasons = nil
	if !Resume(&s.run) {
		t.Fatal("Resume")
	}
	s.tick()
	if got := s.phases(); got != "Running w1=GateAfter w2=Waiting s1=Waiting" {
		t.Errorf("resumed: %s", got)
	}
}

func TestSettleStartsOverWhenAnAlertFires(t *testing.T) {
	s := newSim(t)
	s.tick() // w1 to GateAfter, settling
	s.tick()
	s.tick()
	s.obs.GateReasons = []string{"alert NodeMemoryPressure pending"}
	s.tick()
	if n := s.run.Status.Nodes[0]; n.Phase != v1alpha1.NodeGateAfter || n.SettleSince != nil {
		t.Fatalf("w1 with an alert: %+v", n)
	}
	s.obs.GateReasons = nil
	for i := 0; i < 5; i++ {
		s.tick()
	}
	// Settling started again when the alert cleared, so 5 minutes from then, not from the first pass.
	if got := s.phases(); got != "Running w1=GateAfter w2=Waiting s1=Waiting" {
		t.Fatalf("4 minutes after the alert cleared: %s", got)
	}
	s.tick()
	if got := s.phases(); got != "Running w1=Done w2=GateAfter s1=Waiting" {
		t.Fatalf("5 minutes after: %s", got)
	}
}

func TestKuredLockHeldWaits(t *testing.T) {
	s := newSim(t)
	s.obs.LockHolders = []string{"w3"}
	s.tick()
	if n := s.run.Status.Nodes[0]; n.Phase != v1alpha1.NodeGateBefore || !strings.Contains(n.Message, "kured's lock held by w3") {
		t.Fatalf("w1: %+v", n)
	}
	// Once started, a node isn't held up by the lock: in a real run the lock is ours by then.
	s.obs.LockHolders = nil
	s.tick()
	s.obs.LockHolders = []string{"w3"}
	for i := 0; i < 5; i++ {
		s.tick()
	}
	if got := s.phases(); !strings.HasPrefix(got, "Running w1=Done w2=GateBefore") {
		t.Errorf("after w1: %s", got)
	}
}

func TestStaleOrFailedStatusWaits(t *testing.T) {
	s := newSim(t)
	st := s.obs.Statuses["w1"]
	st.Error = "dnf5 exited 1"
	s.obs.Statuses["w1"] = st
	s.tick()
	if n := s.run.Status.Nodes[0]; n.Phase != v1alpha1.NodeGateBefore || n.Message != "waiting: w1's last check failed: dnf5 exited 1" {
		t.Fatalf("failed check: %+v", n)
	}
	st.Error = ""
	old := metav1.NewTime(s.now.Add(-time.Hour))
	st.CheckedAt = &old
	if r := statusReasons("w1", s.p, Observation{Statuses: map[string]v1alpha1.NodeUpdateStatusStatus{"w1": st}}, s.now); len(r) != 1 || !strings.Contains(r[0], "1h0m0s old") {
		t.Errorf("stale: %v", r)
	}
}

func TestNothingToDoAnyMore(t *testing.T) {
	s := newSim(t)
	st := s.obs.Statuses["w1"]
	st.Packages, st.Pending = nil, 0 // upgraded by hand since the plan
	s.obs.Statuses["w1"] = st
	s.tick()
	if n := s.run.Status.Nodes[0]; n.Phase != v1alpha1.NodeDone || n.Steps[len(n.Steps)-1].Message != "nothing to do any more" {
		t.Fatalf("w1: %+v", n)
	}
	if s.run.Status.Nodes[1].Phase != v1alpha1.NodeGateAfter {
		t.Errorf("w2 didn't start straight after: %s", s.phases())
	}
}

func TestWindowClosesAndSuspend(t *testing.T) {
	s := newSim(t)
	end := metav1.NewTime(s.now.Add(3 * time.Minute))
	s.run.Status.WindowEnd = &end
	for i := 0; i < 10; i++ {
		s.tick()
	}
	// w1 started before the end, so it finishes; w2 doesn't start after it.
	if got := s.phases(); got != "Incomplete w1=Done w2=Waiting s1=Waiting" {
		t.Errorf("window closed: %s", got)
	}
	for _, l := range s.log {
		if l == "NodeStarted: w2" {
			t.Error("w2 started after the window closed")
		}
	}

	// A node whose gates are still failing at the end goes back to Waiting: nothing was done to it.
	s = newSim(t)
	s.run.Status.WindowEnd = &metav1.Time{Time: s.now.Add(3 * time.Minute)}
	s.obs.GateReasons = []string{"node w2 not Ready"}
	for i := 0; i < 5; i++ {
		s.tick()
	}
	if got := s.phases(); got != "Incomplete w1=Waiting w2=Waiting s1=Waiting" {
		t.Errorf("window closed during the gates: %s", got)
	}

	s = newSim(t)
	s.p.Suspend = true
	s.tick()
	if got := s.phases(); got != "Incomplete w1=Waiting w2=Waiting s1=Waiting" {
		t.Errorf("suspended: %s", got)
	}
}
