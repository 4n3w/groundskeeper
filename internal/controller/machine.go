package controller

import (
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

const (
	defaultSettle       = 5 * time.Minute
	defaultMaxWait      = 2 * time.Hour
	defaultMaxStatusAge = 30 * time.Minute
)

// Observation is what the controller saw of the cluster this tick: everything Advance decides from, so Advance itself
// touches nothing and every path through it can be tested.
type Observation struct {
	// GateReasons are why the cluster-wide gates fail now (alerts, HTTP checks, nodes); empty when they pass.
	GateReasons []string
	Nodes       map[string]corev1.Node
	Statuses    map[string]v1alpha1.NodeUpdateStatusStatus
	// LockHolders hold kured's lock now. Only read when the policy takes it.
	LockHolders []string
	// Drain previews draining the node whose turn it is.
	Drain map[string]DrainPreview
}

// Event is one for the run's record (a Kubernetes Event, and a log line).
type Event struct {
	Type    string // Normal or Warning
	Reason  string
	Message string
}

func dur(d *metav1.Duration, def time.Duration) time.Duration {
	if d == nil || d.Duration <= 0 {
		return def
	}
	return d.Duration
}

// Advance takes a Running run as far as it can go now: through any number of quick steps (a node done, the next
// one's gates passing at once), stopping wherever it has to wait. It changes run in place and returns the events.
func Advance(run *v1alpha1.UpdateRun, p v1alpha1.UpdatePolicySpec, obs Observation, now time.Time) []Event {
	var events []Event
	st := &run.Status
	t := metav1.NewTime(now)
	finish := func(phase v1alpha1.RunPhase, typ, msg string) {
		st.Phase, st.Message, st.FinishedAt = phase, msg, &t
		events = append(events, Event{typ, "Run" + string(phase), msg})
	}
	enter := func(n *v1alpha1.RunNode, phase v1alpha1.NodePhase) {
		n.Phase, n.PhaseSince, n.SettleSince = phase, &t, nil
	}
	wait := func(n *v1alpha1.RunNode, msg string) {
		if n.Message != msg {
			n.Message = msg
			events = append(events, Event{"Normal", "Waiting", n.Name + ": " + msg})
		}
	}
	step := func(n *v1alpha1.RunNode, name, msg string) {
		n.Steps = append(n.Steps, v1alpha1.Step{At: t, Step: name, Message: msg})
	}
	maxWait := dur(p.Gates.MaxWait, defaultMaxWait)
	settle := dur(p.Gates.Settle, defaultSettle)

loop:
	for guard := 0; guard < 4*len(st.Nodes)+4 && st.Phase == v1alpha1.RunRunning; guard++ {
		n := current(st)
		if n == nil {
			done := 0
			for _, rn := range st.Nodes {
				if rn.Phase == v1alpha1.NodeDone {
					done++
				}
			}
			finish(v1alpha1.RunSucceeded, "Normal", fmt.Sprintf("%d nodes done", done))
			break
		}
		switch n.Phase {
		case v1alpha1.NodeWaiting:
			if st.WindowEnd != nil && !now.Before(st.WindowEnd.Time) {
				finish(v1alpha1.RunIncomplete, "Warning", fmt.Sprintf("the window closed with %d nodes left", left(st)))
				continue
			}
			if p.Suspend {
				finish(v1alpha1.RunIncomplete, "Warning", fmt.Sprintf("the policy was suspended with %d nodes left", left(st)))
				continue
			}
			enter(n, v1alpha1.NodeGateBefore)
			n.StartedAt, n.Message = &t, ""
			events = append(events, Event{"Normal", "NodeStarted", n.Name})

		case v1alpha1.NodeGateBefore:
			// Nothing has been done to the node yet, so a closed window stops it here too.
			if st.WindowEnd != nil && !now.Before(st.WindowEnd.Time) {
				n.Phase, n.PhaseSince, n.StartedAt = v1alpha1.NodeWaiting, nil, nil
				n.Message = "the window closed before its gates passed"
				finish(v1alpha1.RunIncomplete, "Warning", fmt.Sprintf("the window closed with %d nodes left", left(st)))
				continue
			}
			reasons := append(statusReasons(n.Name, p, obs, now), obs.GateReasons...)
			if p.Kured != nil && p.Kured.Lock && len(obs.LockHolders) > 0 {
				reasons = append(reasons, "kured's lock held by "+strings.Join(obs.LockHolders, ", "))
			}
			if len(reasons) > 0 {
				if now.Sub(n.PhaseSince.Time) >= maxWait {
					fail(n, &t, fmt.Sprintf("the gates before it didn't pass in %s: %s", maxWait, strings.Join(reasons, "; ")))
					events = append(events, Event{"Warning", "NodeFailed", n.Name + ": " + n.Message})
					finish(v1alpha1.RunFailed, "Warning", n.Name+": "+n.Message)
					continue
				}
				wait(n, "waiting: "+strings.Join(reasons, "; "))
				break loop
			}
			status := obs.Statuses[n.Name]
			describe(n, p, status)
			n.Message = ""
			step(n, "gates", "passed")
			if !needsWork(p, status) {
				step(n, "upgrade", "nothing to do any more")
				enter(n, v1alpha1.NodeDone)
				n.FinishedAt = &t
				events = append(events, Event{"Normal", "NodeDone", n.Name + ": nothing to do any more"})
				continue
			}
			wouldDo(n, p, obs, step)
			enter(n, v1alpha1.NodeGateAfter)

		case v1alpha1.NodeGateAfter:
			if len(obs.GateReasons) > 0 {
				n.SettleSince = nil
				if now.Sub(n.PhaseSince.Time) >= maxWait {
					fail(n, &t, fmt.Sprintf("the gates after it didn't pass in %s: %s", maxWait, strings.Join(obs.GateReasons, "; ")))
					events = append(events, Event{"Warning", "NodeFailed", n.Name + ": " + n.Message})
					finish(v1alpha1.RunFailed, "Warning", n.Name+": "+n.Message)
					continue
				}
				wait(n, "waiting after: "+strings.Join(obs.GateReasons, "; "))
				break loop
			}
			if n.SettleSince == nil {
				n.SettleSince = &t
				events = append(events, Event{"Normal", "Settling", fmt.Sprintf("%s: the gates pass; settling for %s", n.Name, settle)})
			}
			if since := now.Sub(n.SettleSince.Time); since < settle {
				n.Message = fmt.Sprintf("settling: the gates have passed for %s of %s", since.Round(time.Second), settle)
				break loop
			}
			step(n, "gates after", fmt.Sprintf("passed, and held for %s", settle))
			enter(n, v1alpha1.NodeDone)
			n.Message, n.FinishedAt = "", &t
			events = append(events, Event{"Normal", "NodeDone", n.Name})
		}
	}
	return events
}

// wouldDo records, for a dry run, each step a real run would take now the gates have passed.
func wouldDo(n *v1alpha1.RunNode, p v1alpha1.UpdatePolicySpec, obs Observation, step func(*v1alpha1.RunNode, string, string)) {
	if p.Kured != nil && p.Kured.Lock {
		step(n, "kured", "would take kured's lock (free)")
	}
	for _, h := range hooksFor(p, obs.Nodes[n.Name], "Before") {
		step(n, "hook "+h.Name, "would run: "+strings.Join(h.Command, " "))
	}
	step(n, "drain", obs.Drain[n.Name].String())
	up := fmt.Sprintf("would upgrade %d packages (%d security)", n.Packages, n.Security)
	if n.Kernel != nil {
		up += fmt.Sprintf(", the kernel %s %s → %s", n.Kernel.Package, n.Kernel.From, n.Kernel.To)
	}
	if len(n.Held) > 0 {
		up += "; held: " + strings.Join(n.Held, ", ")
	}
	step(n, "upgrade", up)
	switch n.Reboot {
	case "Yes":
		step(n, "reboot", "would reboot, and wait for the node Ready with a new boot ID")
	case "No":
		step(n, "reboot", "wouldn't reboot (reboot: Never)")
	default:
		step(n, "reboot", "would reboot only if the upgrade asks for one")
	}
	for _, h := range hooksFor(p, obs.Nodes[n.Name], "After") {
		step(n, "hook "+h.Name, "would run: "+strings.Join(h.Command, " "))
	}
	release := "would uncordon"
	if p.Kured != nil && p.Kured.Lock {
		release += " and release kured's lock"
	}
	step(n, "uncordon", release)
}

func hooksFor(p v1alpha1.UpdatePolicySpec, node corev1.Node, when string) []v1alpha1.Hook {
	var hs []v1alpha1.Hook
	for _, h := range p.Hooks {
		if !strings.EqualFold(h.When, when) {
			continue
		}
		sel, err := selector(h.Selector)
		if err == nil && sel.Matches(labels.Set(node.Labels)) {
			hs = append(hs, h)
		}
	}
	return hs
}

// statusReasons are why a node's own status isn't good enough to start it: none, a failed check, or too old.
func statusReasons(node string, p v1alpha1.UpdatePolicySpec, obs Observation, now time.Time) []string {
	st, ok := obs.Statuses[node]
	switch {
	case !ok:
		return []string{"no NodeUpdateStatus for " + node}
	case st.Error != "":
		return []string{node + "'s last check failed: " + st.Error}
	case st.CheckedAt == nil:
		return []string{node + "'s status has no check time"}
	}
	if age, maxAge := now.Sub(st.CheckedAt.Time), dur(p.Gates.MaxStatusAge, defaultMaxStatusAge); age > maxAge {
		return []string{fmt.Sprintf("%s's status is %s old (gates.maxStatusAge %s)", node, age.Round(time.Minute), maxAge)}
	}
	return nil
}

func current(st *v1alpha1.UpdateRunStatus) *v1alpha1.RunNode {
	for i := range st.Nodes {
		switch st.Nodes[i].Phase {
		case v1alpha1.NodeWaiting, v1alpha1.NodeGateBefore, v1alpha1.NodeGateAfter:
			return &st.Nodes[i]
		}
	}
	return nil
}

func left(st *v1alpha1.UpdateRunStatus) int {
	n := 0
	for _, rn := range st.Nodes {
		if rn.Phase == v1alpha1.NodeWaiting {
			n++
		}
	}
	return n
}

func fail(n *v1alpha1.RunNode, t *metav1.Time, msg string) {
	n.Phase, n.Message, n.FinishedAt, n.PhaseSince = v1alpha1.NodeFailed, msg, t, t
}

// Resume puts a Failed run's failed node back to Waiting, so the next Advance starts it again.
func Resume(run *v1alpha1.UpdateRun) bool {
	if run.Status.Phase != v1alpha1.RunFailed {
		return false
	}
	for i := range run.Status.Nodes {
		if n := &run.Status.Nodes[i]; n.Phase == v1alpha1.NodeFailed {
			n.Phase, n.Message, n.PhaseSince, n.SettleSince, n.FinishedAt = v1alpha1.NodeWaiting, "resumed", nil, nil, nil
		}
	}
	run.Status.Phase, run.Status.Message, run.Status.FinishedAt = v1alpha1.RunRunning, "resumed", nil
	return true
}
