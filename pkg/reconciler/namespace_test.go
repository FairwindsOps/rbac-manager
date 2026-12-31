package reconciler

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	rbacmanagerv1beta1 "github.com/fairwindsops/rbac-manager/pkg/apis/rbacmanager/v1beta1"
)

var devSelector = rbacmanagerv1beta1.RoleBinding{
	ClusterRole:       "view",
	NamespaceSelector: metav1.LabelSelector{MatchLabels: map[string]string{"team": "dev"}},
}

func newNamespace(name, team string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"team": team}}}
}

func newDefinition(name string, subject rbacv1.Subject, roleBindings ...rbacmanagerv1beta1.RoleBinding) rbacmanagerv1beta1.RBACDefinition {
	return rbacmanagerv1beta1.RBACDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		RBACBindings: []rbacmanagerv1beta1.RBACBinding{{
			Name:         "test",
			Subjects:     []rbacmanagerv1beta1.Subject{{Subject: subject}},
			RoleBindings: roleBindings,
		}},
	}
}

var (
	user = rbacv1.Subject{Kind: rbacv1.UserKind, Name: "jan"}
	bot  = rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "bot", Namespace: "web"}
)

// managedObjects returns namespace/name of all Role Bindings and Service Accounts.
func managedObjects(t *testing.T, client *fake.Clientset) (roleBindings, serviceAccounts []string) {
	rbs, err := client.RbacV1().RoleBindings("").List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)
	for _, rb := range rbs.Items {
		roleBindings = append(roleBindings, rb.Namespace+"/"+rb.Name)
	}
	sas, err := client.CoreV1().ServiceAccounts("").List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)
	for _, sa := range sas.Items {
		serviceAccounts = append(serviceAccounts, sa.Namespace+"/"+sa.Name)
	}
	return roleBindings, serviceAccounts
}

func TestNamespaceChangeRequestsDoNotDependOnDefinitions(t *testing.T) {
	client := fake.NewSimpleClientset()
	r := Reconciler{Clientset: client}
	web := newNamespace("web", "dev")
	rbacDefs := []rbacmanagerv1beta1.RBACDefinition{
		newDefinition("one", user, devSelector),
		newDefinition("two", user, devSelector),
		newDefinition("three", bot, devSelector),
	}
	require.NoError(t, r.reconcileNamespace(rbacDefs, web))
	client.ClearActions()

	require.NoError(t, r.reconcileNamespace(rbacDefs, web))

	require.Len(t, client.Actions(), 2, "one list of Service Accounts and one of Role Bindings")
	for _, action := range client.Actions() {
		assert.Equal(t, "list", action.GetVerb())
		assert.Equal(t, "web", action.GetNamespace())
	}
}

func TestNamespaceChange(t *testing.T) {
	invalid := newDefinition("invalid", user, devSelector, rbacmanagerv1beta1.RoleBinding{ClusterRole: "view"})
	fixed := rbacmanagerv1beta1.RoleBinding{ClusterRole: "edit", Namespace: "web"}
	elsewhere := rbacmanagerv1beta1.RoleBinding{ClusterRole: "edit", Namespace: "api"}

	for name, tc := range map[string]struct {
		before, after   []rbacmanagerv1beta1.RBACDefinition
		team            string
		expectError     bool
		roleBindings    []string
		serviceAccounts []string
	}{
		"new namespace matches": {
			after:        []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", user, devSelector), newDefinition("two", user, devSelector)},
			team:         "dev",
			roleBindings: []string{"web/one-test-view", "web/two-test-view"},
		},
		"new namespace does not match": {
			after: []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", user, devSelector)},
			team:  "ops",
		},
		"namespace stops matching": {
			before:       []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", user, devSelector, fixed)},
			after:        []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", user, devSelector, fixed)},
			team:         "ops",
			roleBindings: []string{"web/one-test-edit"},
		},
		"definition without selector": {
			after:           []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", bot, fixed, elsewhere)},
			team:            "ops",
			roleBindings:    []string{"web/one-test-edit"},
			serviceAccounts: []string{"web/bot"},
		},
		"service account no longer requested": {
			before:       []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", bot, devSelector)},
			after:        []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", user, devSelector)},
			team:         "dev",
			roleBindings: []string{"web/one-test-view"},
		},
		"invalid definition is left alone and does not block others": {
			before:       []rbacmanagerv1beta1.RBACDefinition{newDefinition("invalid", user, devSelector)},
			after:        []rbacmanagerv1beta1.RBACDefinition{invalid, newDefinition("one", user, devSelector)},
			team:         "dev",
			expectError:  true,
			roleBindings: []string{"web/invalid-test-view", "web/one-test-view"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			r := Reconciler{Clientset: client}
			require.NoError(t, r.reconcileNamespace(tc.before, newNamespace("web", "dev")))

			err := r.reconcileNamespace(tc.after, newNamespace("web", tc.team))

			assert.Equal(t, tc.expectError, err != nil, "error: %v", err)
			roleBindings, serviceAccounts := managedObjects(t, client)
			assert.ElementsMatch(t, tc.roleBindings, roleBindings)
			assert.ElementsMatch(t, tc.serviceAccounts, serviceAccounts)
		})
	}
}

func TestNamespaceChangeLeavesOtherNamespacesAlone(t *testing.T) {
	client := fake.NewSimpleClientset()
	r := Reconciler{Clientset: client}
	rbacDefs := []rbacmanagerv1beta1.RBACDefinition{newDefinition("one", bot, devSelector)}
	require.NoError(t, r.reconcileNamespace(rbacDefs, newNamespace("web", "dev")))

	require.NoError(t, r.reconcileNamespace(rbacDefs, newNamespace("api", "ops")))

	roleBindings, serviceAccounts := managedObjects(t, client)
	assert.Equal(t, []string{"web/one-test-view"}, roleBindings)
	assert.Equal(t, []string{"web/bot"}, serviceAccounts)
}
