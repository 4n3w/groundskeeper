package controller

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// DrainPreview is what draining a node would do now: the pods it would evict, and what would hold the drain up.
type DrainPreview struct {
	Evict    []string // namespace/name
	Problems []string
}

func (d DrainPreview) String() string {
	s := fmt.Sprintf("would cordon and drain: %d pods to evict", len(d.Evict))
	if len(d.Evict) > 0 {
		s += " (" + strings.Join(d.Evict, ", ") + ")"
	}
	if len(d.Problems) > 0 {
		s += "; would hold it up: " + strings.Join(d.Problems, "; ")
	}
	return s
}

// PreviewDrain works out a drain the way `kubectl drain --ignore-daemonsets` does, without doing it: DaemonSet pods,
// static (mirror) pods and finished pods stay; the rest are evicted. A pod with no controller wouldn't come back,
// one with emptyDir data loses it unless the policy allows that, and a PodDisruptionBudget with no disruption
// allowed now makes the eviction wait.
func PreviewDrain(pods []corev1.Pod, pdbs []policyv1.PodDisruptionBudget, deleteEmptyDirData bool) DrainPreview {
	var d DrainPreview
	for _, pod := range pods {
		if _, mirror := pod.Annotations[corev1.MirrorPodAnnotationKey]; mirror {
			continue
		}
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		owner := metav1.GetControllerOf(&pod)
		if owner != nil && owner.Kind == "DaemonSet" {
			continue
		}
		id := pod.Namespace + "/" + pod.Name
		d.Evict = append(d.Evict, id)
		if owner == nil {
			d.Problems = append(d.Problems, id+" has no controller, so it wouldn't come back")
		}
		if !deleteEmptyDirData {
			for _, v := range pod.Spec.Volumes {
				if v.EmptyDir != nil {
					d.Problems = append(d.Problems, id+" has emptyDir data (drain.deleteEmptyDirData is false)")
					break
				}
			}
		}
		for _, pdb := range pdbs {
			if pdb.Namespace != pod.Namespace || pdb.Status.DisruptionsAllowed > 0 {
				continue
			}
			sel, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
			if err != nil || sel.Empty() || !sel.Matches(labels.Set(pod.Labels)) {
				continue
			}
			d.Problems = append(d.Problems, fmt.Sprintf("%s: PodDisruptionBudget %s allows no disruption now", id, pdb.Name))
		}
	}
	sort.Strings(d.Evict)
	sort.Strings(d.Problems)
	return d
}
