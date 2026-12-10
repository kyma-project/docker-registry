package controllers

import (
	"context"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	// managedDeploymentNamespace is the namespace where the operator manages its Deployment.
	// Must stay in sync with the CR-namespace assumption used in fsm.go (secretCacheKey) and
	// main.go (BaseNamespace): the watch is scoped to this literal namespace while the health
	// read in deployment_health.go uses s.instance.GetNamespace(); they coincide only under
	// the single-namespace deployment model.
	managedDeploymentNamespace = "docker-registry"

	// managedDeploymentLabel is the label key/value pair used to scope the Deployment watch to only
	// Deployments owned by this operator.
	managedDeploymentLabelKey   = "app.kubernetes.io/managed-by"
	managedDeploymentLabelValue = "dockerregistry-operator"
)

// deploymentSource returns a scoped source.SyncingSource that watches full appsv1.Deployment objects
// (not PartialObjectMetadata, because .status.conditions is required) in the docker-registry namespace,
// filtered to the label app.kubernetes.io/managed-by=dockerregistry-operator.
//
// The source uses a private cache (separate from the manager's shared cache) to give this watch a
// namespace+label-filtered event stream for the managed Deployment. The main manager cache remains
// cluster-wide for Deployments (only corev1.Secret is label-scoped there); this cache is therefore
// additive, not a narrowing of the main cache.
func deploymentSource(mgr manager.Manager, mapFunc func(context.Context, client.Object) []ctrl.Request) (source.SyncingSource, error) {
	deploymentCache, err := ctrlcache.New(mgr.GetConfig(), ctrlcache.Options{
		Scheme: mgr.GetScheme(),
		Mapper: mgr.GetRESTMapper(),
		DefaultNamespaces: map[string]ctrlcache.Config{
			managedDeploymentNamespace: {},
		},
		ByObject: map[client.Object]ctrlcache.ByObject{
			&appsv1.Deployment{}: {
				Label: labels.SelectorFromSet(labels.Set{
					managedDeploymentLabelKey: managedDeploymentLabelValue,
				}),
			},
		},
	})
	if err != nil {
		return nil, err
	}

	if err := mgr.Add(deploymentCache); err != nil {
		return nil, err
	}

	eventHandler := handler.TypedEnqueueRequestsFromMapFunc(
		func(ctx context.Context, deployment *appsv1.Deployment) []ctrl.Request {
			return mapFunc(ctx, deployment)
		})

	// deploymentStatusChanged filters out informer resyncs: only a changed ResourceVersion
	// means the Deployment status (or spec) actually changed.
	return source.Kind(deploymentCache, &appsv1.Deployment{}, eventHandler, deploymentStatusChanged), nil
}

// deploymentStatusChanged passes events where the Deployment's ResourceVersion changed and drops
// informer resyncs, which repeat the same update with an identical ResourceVersion.
var deploymentStatusChanged = predicate.TypedResourceVersionChangedPredicate[*appsv1.Deployment]{}

// mapDeploymentToDockerRegistryCRs enqueues every DockerRegistry CR in the same namespace as the
// given Deployment, so that any status change to the operator-managed Deployment triggers a
// reconciliation of the CR.
func (sr *dockerRegistryReconciler) mapDeploymentToDockerRegistryCRs(ctx context.Context, obj client.Object) []ctrl.Request {
	log := sr.log.With("watcher", "managed_deployment")

	list := &v1alpha1.DockerRegistryList{}
	err := sr.client.List(ctx, list, client.InNamespace(obj.GetNamespace()))
	if err != nil {
		log.Errorf("error listing dockerregistry objects: %s", err.Error())
		return nil
	}

	requests := []ctrl.Request{}
	for _, dockerRegistry := range list.Items {
		log.Debugf("retriggering reconciliation for DockerRegistry %s/%s due to Deployment %s status change",
			dockerRegistry.GetNamespace(), dockerRegistry.GetName(), obj.GetName())
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKey{
			Namespace: dockerRegistry.GetNamespace(),
			Name:      dockerRegistry.GetName(),
		}})
	}

	return requests
}
