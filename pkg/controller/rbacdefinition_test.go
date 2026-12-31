package controller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	rbacmanagerv1beta1 "github.com/fairwindsops/rbac-manager/pkg/apis/rbacmanager/v1beta1"
)

type definitionGetter struct {
	client.Client
	rbacDef *rbacmanagerv1beta1.RBACDefinition
}

func (g definitionGetter) Get(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	g.rbacDef.DeepCopyInto(obj.(*rbacmanagerv1beta1.RBACDefinition))
	return nil
}

func TestResourcesOfDeletedDefinitionAreNotRestored(t *testing.T) {
	now := metav1.Now()
	for name, tc := range map[string]struct {
		deletionTimestamp *metav1.Time
		expected          int
	}{
		"active":        {nil, 1},
		"being deleted": {&now, 0},
	} {
		t.Run(name, func(t *testing.T) {
			rbacDef := &rbacmanagerv1beta1.RBACDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:              "example",
					DeletionTimestamp: tc.deletionTimestamp,
				},
				RBACBindings: []rbacmanagerv1beta1.RBACBinding{{
					Name:                "admins",
					Subjects:            []rbacmanagerv1beta1.Subject{{Subject: rbacv1.Subject{Kind: rbacv1.UserKind, Name: "jan"}}},
					ClusterRoleBindings: []rbacmanagerv1beta1.ClusterRoleBinding{{ClusterRole: "admin"}},
				}},
			}
			clientset := fake.NewSimpleClientset()
			r := &ReconcileRBACDefinition{Client: definitionGetter{rbacDef: rbacDef}, clientset: clientset}

			_, err := r.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Name: rbacDef.Name}})
			require.NoError(t, err)

			bindings, err := clientset.RbacV1().ClusterRoleBindings().List(context.TODO(), metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, bindings.Items, tc.expected)
		})
	}
}
