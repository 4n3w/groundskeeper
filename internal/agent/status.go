package agent

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
)

// StatusWriter keeps the node's NodeUpdateStatus current: created on the first report, owned by its Node, then its
// status subresource updated on each check.
type StatusWriter struct {
	Node    string
	Dynamic dynamic.Interface
	Core    kubernetes.Interface
}

func (w StatusWriter) Report(ctx context.Context, st v1alpha1.NodeUpdateStatusStatus) error {
	res := w.Dynamic.Resource(v1alpha1.NodeUpdateStatusResource)
	obj, err := res.Get(ctx, w.Node, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		obj, err = w.create(ctx)
	}
	if err != nil {
		return fmt.Errorf("NodeUpdateStatus %s: %w", w.Node, err)
	}
	status, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&st)
	if err != nil {
		return err
	}
	obj.Object["status"] = status
	if _, err := res.UpdateStatus(ctx, obj, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("NodeUpdateStatus %s status: %w", w.Node, err)
	}
	return nil
}

func (w StatusWriter) create(ctx context.Context) (*unstructured.Unstructured, error) {
	node, err := w.Core.CoreV1().Nodes().Get(ctx, w.Node, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	nus := &v1alpha1.NodeUpdateStatus{
		TypeMeta: metav1.TypeMeta{APIVersion: v1alpha1.Group + "/" + v1alpha1.Version, Kind: "NodeUpdateStatus"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   w.Node,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "groundskeeper"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1", Kind: "Node", Name: node.Name, UID: node.UID,
			}},
		},
	}
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(nus)
	if err != nil {
		return nil, err
	}
	delete(u, "status")
	return w.Dynamic.Resource(v1alpha1.NodeUpdateStatusResource).Create(ctx, &unstructured.Unstructured{Object: u}, metav1.CreateOptions{})
}
