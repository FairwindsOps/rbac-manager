/*
Copyright 2018 FairwindsOps Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	rbacmanagerv1beta1 "github.com/fairwindsops/rbac-manager/pkg/apis/rbacmanager/v1beta1"
	"github.com/fairwindsops/rbac-manager/pkg/kube"
)

// CacheOptions limits the manager's cache of owned resource types to objects managed by RBAC Manager.
func CacheOptions() cache.Options {
	managed := cache.ByObject{Label: labels.SelectorFromSet(kube.Labels)}
	return cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&corev1.ServiceAccount{}:     managed,
			&rbacv1.ClusterRoleBinding{}: managed,
			&rbacv1.RoleBinding{}:        managed,
		},
	}
}

// Add creates a new RBACDefinition Controller and adds it to the Manager.
// The Manager will set fields on the Controller and Start it.
func Add(mgr manager.Manager) error {
	rbacDef := &rbacmanagerv1beta1.RBACDefinition{}
	c, err := addController(mgr, newRbacDefReconciler(mgr), "rbacdefinition", rbacDef)

	if err != nil {
		slog.Error("Error adding RBAC Definition reconciler", "error", err)
		return err
	}

	err = watchOwnedResources(mgr, c)

	if err != nil {
		slog.Error("Error watching resources owned by RBAC Definitions", "error", err)
		return err
	}

	namespace := &corev1.Namespace{}
	_, err = addController(mgr, newNamespaceReconciler(mgr), "namespace", namespace)

	if err != nil {
		slog.Error("Error adding Namespace reconciler", "error", err)
		return err
	}

	return nil
}

// add adds a new Controller to mgr with r as the reconcile.Reconciler
func addController(mgr manager.Manager, r reconcile.Reconciler, name string, cType client.Object) (controller.Controller, error) {
	// Create a new controller
	c, err := controller.New(name, mgr, controller.Options{Reconciler: r})
	if err != nil {
		return nil, err
	}

	// Watch for changes to Resource
	err = c.Watch(source.Kind(mgr.GetCache(), cType, &handler.EnqueueRequestForObject{}))

	if err != nil {
		return nil, err
	}

	return c, nil
}

// watchOwnedResources reconciles an RBACDefinition when a resource it owns is modified or deleted
func watchOwnedResources(mgr manager.Manager, c controller.Controller) error {
	enqueueOwner := handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &rbacmanagerv1beta1.RBACDefinition{})

	// Informers also report existing objects as created on startup, and as updated on every resync.
	changed := predicate.And(
		predicate.ResourceVersionChangedPredicate{},
		predicate.Funcs{CreateFunc: func(event.CreateEvent) bool { return false }},
	)

	for _, owned := range []client.Object{&corev1.ServiceAccount{}, &rbacv1.ClusterRoleBinding{}, &rbacv1.RoleBinding{}} {
		if err := c.Watch(source.Kind(mgr.GetCache(), owned, enqueueOwner, changed)); err != nil {
			return err
		}
	}

	return nil
}
