package controller

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/fairwindsops/rbac-manager/pkg/apis"
	rbacmanagerv1beta1 "github.com/fairwindsops/rbac-manager/pkg/apis/rbacmanager/v1beta1"
)

// Reflectors treat an empty watch shorter than a second as an error, and list again.
const watchDuration = 1100 * time.Millisecond

type watchEvent struct {
	resource string
	version  int
	Type     string         `json:"type"`
	Object   map[string]any `json:"object"`
}

// apiServer is a minimal API server that ends watches of managed resources after watchDuration,
// as kube-apiserver does when the watch request times out. Watches of RBACDefinitions and Namespaces
// stay open, because reopening those can trigger a reconcile that would restore the resources too.
type apiServer struct {
	sync.Mutex
	version int
	objects map[string]map[string]map[string]any // resource -> name -> object
	events  []watchEvent
	closed  map[string]int // resource -> number of watches that have ended
}

func (s *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resource, name := parsePath(r.URL.Path)
	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.URL.Query().Get("sendInitialEvents") != "":
		// Streaming lists are not supported, clients fall back to a regular list.
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure, Reason: metav1.StatusReasonInvalid, Code: http.StatusUnprocessableEntity,
		})
	case r.URL.Query().Get("watch") != "":
		s.serveWatch(w, r, resource)
	case r.Method == http.MethodPost:
		object := map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&object); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.store(resource, object)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(object)
	case name != "":
		s.Lock()
		defer s.Unlock()
		_ = json.NewEncoder(w).Encode(s.objects[resource][name])
	default:
		s.Lock()
		defer s.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]any{"resourceVersion": strconv.Itoa(s.version)},
			"items":    slices.Collect(maps.Values(s.objects[resource])),
		})
	}
}

func (s *apiServer) serveWatch(w http.ResponseWriter, r *http.Request, resource string) {
	sent, err := strconv.Atoi(r.URL.Query().Get("resourceVersion"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var timeout <-chan time.Time
	if resource != "rbacdefinitions" && resource != "namespaces" {
		timeout = time.After(watchDuration)
	}
	for {
		s.Lock()
		for _, event := range s.events {
			if event.resource == resource && event.version > sent {
				_ = json.NewEncoder(w).Encode(event)
				sent = event.version
			}
		}
		s.Unlock()
		w.(http.Flusher).Flush()

		select {
		case <-r.Context().Done():
			return
		case <-timeout:
			s.Lock()
			s.closed[resource]++
			s.Unlock()
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *apiServer) store(resource string, object map[string]any) {
	s.Lock()
	defer s.Unlock()
	metadata := object["metadata"].(map[string]any)
	s.version++
	metadata["resourceVersion"] = strconv.Itoa(s.version)
	if s.objects[resource] == nil {
		s.objects[resource] = map[string]map[string]any{}
	}
	s.objects[resource][metadata["name"].(string)] = object
	s.events = append(s.events, watchEvent{resource, s.version, "ADDED", object})
}

func (s *apiServer) deleteAll(resource string) {
	s.Lock()
	defer s.Unlock()
	for name, object := range s.objects[resource] {
		s.version++
		delete(s.objects[resource], name)
		s.events = append(s.events, watchEvent{resource, s.version, "DELETED", object})
	}
}

// parsePath splits /api/v1/[namespaces/<ns>/]<resource>[/<name>] and its /apis/<group>/<version> form.
func parsePath(path string) (resource, name string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if parts[0] == "api" {
		parts = parts[2:]
	} else {
		parts = parts[3:]
	}
	if len(parts) > 2 && parts[0] == "namespaces" {
		parts = parts[2:]
	}
	if len(parts) > 1 {
		name = parts[1]
	}
	return parts[0], name
}

func (s *apiServer) count(resource string) int {
	s.Lock()
	defer s.Unlock()
	return len(s.objects[resource])
}

func (s *apiServer) closedWatches(resource string) int {
	s.Lock()
	defer s.Unlock()
	return s.closed[resource]
}

func TestDeletedResourcesAreRestoredAfterWatchEnds(t *testing.T) {
	rbacDef := rbacmanagerv1beta1.RBACDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacmanagerv1beta1.SchemeGroupVersion.String(), Kind: "RBACDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: "example", UID: "1"},
		RBACBindings: []rbacmanagerv1beta1.RBACBinding{{
			Name: "bot",
			Subjects: []rbacmanagerv1beta1.Subject{{
				Subject: rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "bot", Namespace: "default"},
			}},
			ClusterRoleBindings: []rbacmanagerv1beta1.ClusterRoleBinding{{ClusterRole: "view"}},
			RoleBindings:        []rbacmanagerv1beta1.RoleBinding{{ClusterRole: "edit", Namespace: "default"}},
		}},
	}

	managed := []string{"serviceaccounts", "clusterrolebindings", "rolebindings"}
	api := &apiServer{objects: map[string]map[string]map[string]any{}, closed: map[string]int{}}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&rbacDef)
	require.NoError(t, err)
	api.store("rbacdefinitions", object)
	startManager(t, api)

	for _, resource := range managed {
		require.Eventually(t, func() bool { return api.count(resource) == 1 && api.closedWatches(resource) > 0 },
			10*time.Second, 10*time.Millisecond, "%s should be created and its first watch should end", resource)
	}

	for _, resource := range managed {
		t.Run(resource, func(t *testing.T) {
			api.deleteAll(resource)
			require.Eventually(t, func() bool { return api.count(resource) == 1 },
				10*time.Second, 10*time.Millisecond, "deleted object should be restored")
		})
	}
}

func startManager(t *testing.T, api *apiServer) {
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	cfg := &rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	mgr, err := manager.New(cfg, manager.Options{
		Cache:   CacheOptions(),
		Metrics: metricsserver.Options{BindAddress: "0"},
		MapperProvider: func(*rest.Config, *http.Client) (meta.RESTMapper, error) {
			mapper := meta.NewDefaultRESTMapper(nil)
			mapper.Add(rbacmanagerv1beta1.SchemeGroupVersion.WithKind("RBACDefinition"), meta.RESTScopeRoot)
			mapper.Add(rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"), meta.RESTScopeRoot)
			mapper.Add(rbacv1.SchemeGroupVersion.WithKind("RoleBinding"), meta.RESTScopeNamespace)
			mapper.Add(corev1.SchemeGroupVersion.WithKind("Namespace"), meta.RESTScopeRoot)
			mapper.Add(corev1.SchemeGroupVersion.WithKind("ServiceAccount"), meta.RESTScopeNamespace)
			return mapper, nil
		},
	})
	require.NoError(t, err)
	require.NoError(t, apis.AddToScheme(mgr.GetScheme()))
	require.NoError(t, Add(mgr))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
}
