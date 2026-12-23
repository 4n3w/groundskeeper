package controller

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// PolicyLabel marks each run with its policy's name.
const PolicyLabel = v1alpha1.Group + "/policy"

// Controller is the loop: every Interval it looks at each policy's window and its run, and moves the run on.
type Controller struct {
	Dynamic  dynamic.Interface
	Core     kubernetes.Interface
	HTTP     *http.Client
	Log      *slog.Logger
	Metrics  *Metrics
	Interval time.Duration
	// EventNamespace is where the runs' Events go; Events about cluster-scoped objects go in "default" by convention.
	EventNamespace string
	Now            func() time.Time
}

func (c *Controller) Run(ctx context.Context) {
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	for {
		if err := c.Tick(ctx); err != nil {
			c.Log.Error("tick", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one pass: start any run whose window has opened, then advance the one running.
func (c *Controller) Tick(ctx context.Context) error {
	now := c.Now()
	policies, err := listAs[v1alpha1.UpdatePolicy](ctx, c.Dynamic, v1alpha1.UpdatePolicyResource)
	if err != nil {
		return fmt.Errorf("listing UpdatePolicies: %w", err)
	}
	runs, err := listAs[v1alpha1.UpdateRun](ctx, c.Dynamic, v1alpha1.UpdateRunResource)
	if err != nil {
		return fmt.Errorf("listing UpdateRuns: %w", err)
	}
	byName := map[string]*v1alpha1.UpdateRun{}
	var running *v1alpha1.UpdateRun
	for i := range runs {
		byName[runs[i].Name] = &runs[i]
		if runs[i].Status.Phase == v1alpha1.RunRunning || (runs[i].Status.Phase == v1alpha1.RunFailed && runs[i].Spec.Resume) {
			running = &runs[i]
		}
	}
	policyByName := map[string]*v1alpha1.UpdatePolicy{}
	sort.Slice(policies, func(i, j int) bool { return policies[i].Name < policies[j].Name })
	for i := range policies {
		policyByName[policies[i].Name] = &policies[i]
	}

	// One run at a time across all policies, so two never work on nodes at once.
	if running == nil {
		for _, p := range policies {
			if p.Spec.Suspend {
				continue
			}
			start, end, open, err := WindowAt(p.Spec.Window, now)
			if err != nil {
				c.Log.Error("policy's window", "policy", p.Name, "error", err)
				continue
			}
			if !open || byName[RunName(p.Name, start)] != nil {
				continue
			}
			run, err := c.start(ctx, p, start, end, now)
			if err != nil {
				c.Log.Error("starting a run", "policy", p.Name, "error", err)
				continue
			}
			byName[run.Name] = run
			runs = append(runs, *run)
			if run.Status.Phase == v1alpha1.RunRunning {
				running = run
				break
			}
		}
	}
	if running != nil {
		if err := c.advance(ctx, running, policyByName[running.Spec.Policy], now); err != nil {
			return fmt.Errorf("UpdateRun %s: %w", running.Name, err)
		}
	}
	if c.Metrics != nil {
		c.Metrics.Observe(runs)
	}
	return nil
}

// start makes the run for a policy's window that has just opened: planned and Running, or NothingToDo, or Failed at
// once when the policy can't run.
func (c *Controller) start(ctx context.Context, p v1alpha1.UpdatePolicy, start, end, now time.Time) (*v1alpha1.UpdateRun, error) {
	t := metav1.NewTime(now)
	we := metav1.NewTime(end)
	run := &v1alpha1.UpdateRun{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1alpha1.Group + "/" + v1alpha1.Version, Kind: "UpdateRun"},
		ObjectMeta: metav1.ObjectMeta{Name: RunName(p.Name, start), Labels: map[string]string{PolicyLabel: p.Name, "app.kubernetes.io/managed-by": "groundskeeper"}},
		Spec:       v1alpha1.UpdateRunSpec{Policy: p.Name, DryRun: p.Spec.DryRun},
		Status:     v1alpha1.UpdateRunStatus{Phase: v1alpha1.RunRunning, StartedAt: &t, WindowEnd: &we},
	}
	var events []Event
	if !p.Spec.DryRun {
		run.Status.Phase, run.Status.FinishedAt = v1alpha1.RunFailed, &t
		run.Status.Message = "real runs aren't built yet (milestone 3): only spec.dryRun: true policies run"
		events = append(events, Event{"Warning", "RunFailed", run.Status.Message})
	} else {
		nodes, statuses, err := c.nodesAndStatuses(ctx)
		if err != nil {
			return nil, err
		}
		plan, upToDate, err := Plan(p.Spec, nodes, statuses)
		if err != nil {
			return nil, fmt.Errorf("policy %s: %w", p.Name, err)
		}
		run.Status.Nodes, run.Status.UpToDate = plan, upToDate
		if current(&run.Status) == nil {
			run.Status.Phase, run.Status.FinishedAt = v1alpha1.RunNothingToDo, &t
			run.Status.Message = fmt.Sprintf("%d nodes, all up to date", upToDate)
			events = append(events, Event{"Normal", "RunNothingToDo", run.Status.Message})
		} else {
			run.Status.Message = fmt.Sprintf("%d nodes to do, %d up to date", left(&run.Status), upToDate)
			events = append(events, Event{"Normal", "RunStarted", run.Status.Message})
		}
	}
	u, err := toUnstructured(run)
	if err != nil {
		return nil, err
	}
	status := u.Object["status"]
	delete(u.Object, "status")
	res := c.Dynamic.Resource(v1alpha1.UpdateRunResource)
	created, err := res.Create(ctx, u, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	created.Object["status"] = status
	if created, err = res.UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
		return nil, err
	}
	out, err := fromUnstructured[v1alpha1.UpdateRun](created)
	if err != nil {
		return nil, err
	}
	c.record(ctx, &out, events)
	return &out, nil
}

func (c *Controller) advance(ctx context.Context, run *v1alpha1.UpdateRun, p *v1alpha1.UpdatePolicy, now time.Time) error {
	res := c.Dynamic.Resource(v1alpha1.UpdateRunResource)
	var events []Event
	if run.Spec.Resume {
		// Clear the request first, so a failed status write can't resume it twice.
		run.Spec.Resume = false
		u, err := toUnstructured(run)
		if err != nil {
			return err
		}
		updated, err := res.Update(ctx, u, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		run.ResourceVersion = updated.GetResourceVersion()
		if Resume(run) {
			events = append(events, Event{"Normal", "RunResumed", "resumed"})
		}
	}
	if p == nil {
		t := metav1.NewTime(now)
		run.Status.Phase, run.Status.FinishedAt, run.Status.Message = v1alpha1.RunFailed, &t, "its UpdatePolicy is gone"
		events = append(events, Event{"Warning", "RunFailed", run.Status.Message})
	} else if run.Status.Phase == v1alpha1.RunRunning {
		obs, err := c.observe(ctx, run, p.Spec)
		if err != nil {
			return err
		}
		events = append(events, Advance(run, p.Spec, obs, now)...)
	}
	u, err := toUnstructured(run)
	if err != nil {
		return err
	}
	if _, err := res.UpdateStatus(ctx, u, metav1.UpdateOptions{}); err != nil {
		return err
	}
	c.record(ctx, run, events)
	return nil
}

// observe gathers what Advance decides from. Only reads.
func (c *Controller) observe(ctx context.Context, run *v1alpha1.UpdateRun, p v1alpha1.UpdatePolicySpec) (Observation, error) {
	nodes, statuses, err := c.nodesAndStatuses(ctx)
	if err != nil {
		return Observation{}, err
	}
	obs := Observation{Nodes: map[string]corev1.Node{}, Statuses: statuses, Drain: map[string]DrainPreview{}}
	for _, n := range nodes {
		obs.Nodes[n.Name] = n
	}
	obs.GateReasons = NodeReasons(nodes)
	if g := p.Gates.Prometheus; g != nil {
		reasons, err := AlertReasons(ctx, c.HTTP, *g)
		if err != nil {
			reasons = []string{"Prometheus: " + err.Error()} // can't see the alerts: the gate fails
		}
		obs.GateReasons = append(obs.GateReasons, reasons...)
	}
	for _, g := range p.Gates.HTTP {
		if r := HTTPReason(ctx, c.HTTP, g); r != "" {
			obs.GateReasons = append(obs.GateReasons, r)
		}
	}
	if k := p.Kured; k != nil && k.Lock {
		ns, name := k.Namespace, k.Name
		if ns == "" {
			ns = "kube-system"
		}
		if name == "" {
			name = "kured"
		}
		ds, err := c.Core.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			obs.LockHolders = []string{fmt.Sprintf("? (can't read DaemonSet %s/%s: %v)", ns, name, err)}
		} else if obs.LockHolders, err = KuredLockHolders(ds.Annotations[KuredLockAnnotation], c.Now()); err != nil {
			obs.LockHolders = []string{"? (can't read kured's lock: " + err.Error() + ")"}
		}
	}
	// Every node still to start, not only the current one: Advance can finish a node and start the next in one pass.
	if current(&run.Status) != nil {
		pods, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return obs, fmt.Errorf("listing Pods: %w", err)
		}
		pdbs, err := c.Core.PolicyV1().PodDisruptionBudgets("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return obs, fmt.Errorf("listing PodDisruptionBudgets: %w", err)
		}
		byNode := map[string][]corev1.Pod{}
		for _, pod := range pods.Items {
			byNode[pod.Spec.NodeName] = append(byNode[pod.Spec.NodeName], pod)
		}
		for _, n := range run.Status.Nodes {
			if n.Phase == v1alpha1.NodeWaiting || n.Phase == v1alpha1.NodeGateBefore {
				obs.Drain[n.Name] = PreviewDrain(byNode[n.Name], pdbs.Items, p.Drain.DeleteEmptyDirData)
			}
		}
	}
	return obs, nil
}

func (c *Controller) nodesAndStatuses(ctx context.Context) ([]corev1.Node, map[string]v1alpha1.NodeUpdateStatusStatus, error) {
	nl, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("listing Nodes: %w", err)
	}
	nus, err := listAs[v1alpha1.NodeUpdateStatus](ctx, c.Dynamic, v1alpha1.NodeUpdateStatusResource)
	if err != nil {
		return nil, nil, fmt.Errorf("listing NodeUpdateStatuses: %w", err)
	}
	statuses := map[string]v1alpha1.NodeUpdateStatusStatus{}
	for _, s := range nus {
		statuses[s.Name] = s.Status
	}
	return nl.Items, statuses, nil
}

// record writes the events, best effort: a run's status is its record, Events are for `kubectl describe`.
func (c *Controller) record(ctx context.Context, run *v1alpha1.UpdateRun, events []Event) {
	for _, e := range events {
		c.Log.Info(e.Message, "run", run.Name, "reason", e.Reason, "type", e.Type)
		now := metav1.NewTime(c.Now())
		ev := &corev1.Event{
			ObjectMeta: metav1.ObjectMeta{GenerateName: run.Name + ".", Namespace: c.EventNamespace},
			InvolvedObject: corev1.ObjectReference{
				APIVersion: v1alpha1.Group + "/" + v1alpha1.Version, Kind: "UpdateRun", Name: run.Name, UID: run.UID,
			},
			Reason: e.Reason, Message: e.Message, Type: e.Type,
			Source:         corev1.EventSource{Component: "groundskeeper-controller"},
			FirstTimestamp: now, LastTimestamp: now, Count: 1,
		}
		if _, err := c.Core.CoreV1().Events(c.EventNamespace).Create(ctx, ev, metav1.CreateOptions{}); err != nil && !apierrors.IsForbidden(err) {
			c.Log.Warn("writing an Event", "run", run.Name, "error", err)
		}
	}
}

func listAs[T any](ctx context.Context, d dynamic.Interface, gvr schema.GroupVersionResource) ([]T, error) {
	l, err := d.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(l.Items))
	for i := range l.Items {
		v, err := fromUnstructured[T](&l.Items[i])
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", gvr.Resource, l.Items[i].GetName(), err)
		}
		out = append(out, v)
	}
	return out, nil
}

func fromUnstructured[T any](u *unstructured.Unstructured) (T, error) {
	var v T
	err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &v)
	return v, err
}

func toUnstructured(v any) (*unstructured.Unstructured, error) {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(v)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: m}, nil
}
