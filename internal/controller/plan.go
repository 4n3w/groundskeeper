package controller

import (
	"fmt"
	"regexp"
	"sort"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// kernelPackage matches the packages that carry a kernel: Debian's and Raspberry Pi OS's linux-image-*, Fedora's
// kernel and its flavours (kernel-core, kernel-16k).
var kernelPackage = regexp.MustCompile(`^(linux-image-.+|kernel|kernel-core|kernel-[0-9a-z]+k(-core)?|raspberrypi-kernel)$`)

func selector(s *metav1.LabelSelector) (labels.Selector, error) {
	if s == nil {
		return labels.Everything(), nil
	}
	return metav1.LabelSelectorAsSelector(s)
}

// Plan lists the nodes a run will take, in order: the policy's groups in turn, each group's nodes by name, and only
// nodes with something to do. A node with no status, or a failed check, is in the plan too: its turn waits for a
// good status. Selected nodes in no group are listed as Skipped. upToDate counts the rest.
func Plan(p v1alpha1.UpdatePolicySpec, nodes []corev1.Node, statuses map[string]v1alpha1.NodeUpdateStatusStatus) (plan []v1alpha1.RunNode, upToDate int, err error) {
	sel, err := selector(p.NodeSelector)
	if err != nil {
		return nil, 0, fmt.Errorf("nodeSelector: %w", err)
	}
	groups := p.Order
	if len(groups) == 0 {
		groups = []v1alpha1.OrderGroup{{Name: "all"}}
	}
	sorted := append([]corev1.Node(nil), nodes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	taken := map[string]bool{}
	for gi, g := range groups {
		gs, err := selector(g.Selector)
		if err != nil {
			return nil, 0, fmt.Errorf("order[%d].selector: %w", gi, err)
		}
		name := g.Name
		if name == "" {
			name = fmt.Sprint(gi + 1)
		}
		for _, n := range sorted {
			set := labels.Set(n.Labels)
			if taken[n.Name] || !sel.Matches(set) || !gs.Matches(set) {
				continue
			}
			taken[n.Name] = true
			st, ok := statuses[n.Name]
			rn := v1alpha1.RunNode{Name: n.Name, Group: name, Phase: v1alpha1.NodeWaiting}
			switch {
			case !ok:
				rn.Message = "no NodeUpdateStatus yet"
			case st.Error != "":
				rn.Message = "its last check failed"
			default:
				describe(&rn, p, st)
				if !needsWork(p, st) {
					upToDate++
					continue
				}
			}
			plan = append(plan, rn)
		}
	}
	for _, n := range sorted {
		if !taken[n.Name] && sel.Matches(labels.Set(n.Labels)) {
			plan = append(plan, v1alpha1.RunNode{Name: n.Name, Phase: v1alpha1.NodeSkipped, Message: "in no group of spec.order"})
		}
	}
	return plan, upToDate, nil
}

// upgradable counts the pending packages the policy doesn't hold.
func upgradable(p v1alpha1.UpdatePolicySpec, st v1alpha1.NodeUpdateStatusStatus) (n, security int, held []string) {
	hold := map[string]bool{}
	for _, h := range p.Packages.Hold {
		hold[h] = true
	}
	for _, pkg := range st.Packages {
		if hold[pkg.Name] {
			held = append(held, pkg.Name)
			continue
		}
		n++
		if pkg.Security {
			security++
		}
	}
	if len(st.Packages) == 0 { // an agent that sent counts only
		n, security = st.Pending, st.SecurityPending
	}
	return n, security, held
}

func needsWork(p v1alpha1.UpdatePolicySpec, st v1alpha1.NodeUpdateStatusStatus) bool {
	n, _, _ := upgradable(p, st)
	return n > 0 || (st.RebootRequired && p.Reboot != v1alpha1.RebootNever)
}

// describe fills in what the node's status says the run would do: the counts, the held packages, the kernel, and
// whether it would reboot.
func describe(rn *v1alpha1.RunNode, p v1alpha1.UpdatePolicySpec, st v1alpha1.NodeUpdateStatusStatus) {
	rn.Packages, rn.Security, rn.Held = upgradable(p, st)
	rn.Kernel = nil
	held := map[string]bool{}
	for _, h := range rn.Held {
		held[h] = true
	}
	for _, pkg := range st.Packages {
		if kernelPackage.MatchString(pkg.Name) && !held[pkg.Name] {
			rn.Kernel = &v1alpha1.KernelChange{Package: pkg.Name, From: pkg.From, To: pkg.To}
			break
		}
	}
	switch {
	case p.Reboot == v1alpha1.RebootNever:
		rn.Reboot = "No"
	case p.Reboot == v1alpha1.RebootAlways, st.RebootRequired, rn.Kernel != nil:
		rn.Reboot = "Yes"
	default:
		rn.Reboot = "IfRequired"
	}
}
