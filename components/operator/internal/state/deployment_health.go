package state

import (
	"context"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/kyma-project/manager-toolkit/installation/base/resource"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

// deploymentAvailable returns true if the Deployment has a condition
// appsv1.DeploymentAvailable with status corev1.ConditionTrue.
// Returns false for nil deployments or if the condition is not found/true.
func deploymentAvailable(deploy *appsv1.Deployment) bool {
	if deploy == nil {
		return false
	}

	for _, cond := range deploy.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable && cond.Status == corev1.ConditionTrue {
			return true
		}
	}

	return false
}

// sFnCheckDeploymentHealth reads the managed Deployment and maps its Available
// condition to the CR state/conditions. It sits between sFnVerifyResources and
// sFnUpdateFinalStatus in the FSM.
//
// It is reached both when the Deployment is fully ready (via the ready tail of
// sFnVerifyResources) and when it is still starting up (via the
// DeploymentVerificationProcessing branch of sFnVerifyResources). To avoid
// raising a spurious Error on first install, it uses ConditionTypeInstalled as
// a signal: if the CR has never reached Installed, the Deployment is simply
// still rolling out and we requeue; if it was previously Installed and the
// Deployment is now gone or unavailable, it is a runtime degradation → Error.
func sFnCheckDeploymentHealth(ctx context.Context, r *reconciler, s *systemState) (stateFn, *ctrl.Result, error) {
	var deploy appsv1.Deployment
	err := r.client.Get(ctx, types.NamespacedName{
		Name:      "dockerregistry",
		Namespace: s.instance.GetNamespace(),
	}, &deploy)

	if err != nil {
		if k8serrors.IsNotFound(err) {
			if s.instance.IsConditionTrue(v1alpha1.ConditionTypeInstalled) {
				// Was previously installed — Deployment disappeared at runtime: degraded.
				s.setState(v1alpha1.StateError)
				s.instance.UpdateConditionTrue(
					v1alpha1.ConditionTypeDeploymentFailure,
					v1alpha1.ConditionReasonDeploymentReplicaFailure,
					"registry deployment not found",
				)
				return stop()
			}
			// Never installed yet — still in the initial rollout; wait.
			return requeueAfter(requeueDuration)
		}
		return stopWithEventualError(err)
	}

	if !deploymentAvailable(&deploy) {
		if s.instance.IsConditionTrue(v1alpha1.ConditionTypeInstalled) {
			// Was previously installed and now unavailable: runtime degradation.
			msg := availableConditionMessage(&deploy)
			s.setState(v1alpha1.StateError)
			s.instance.UpdateConditionTrue(
				v1alpha1.ConditionTypeDeploymentFailure,
				v1alpha1.ConditionReasonDeploymentReplicaFailure,
				msg,
			)
			return stop()
		}
		// Never installed yet — Deployment exists but is still starting up; wait.
		return requeueAfter(requeueDuration)
	}

	// Available==True but the rollout is not yet complete (UnavailableReplicas>0, Progressing not
	// yet NewReplicaSetAvailable, or ObservedGeneration lags Generation). Treat as in-progress:
	// do NOT flip to Ready, do NOT raise an Error. Requeue and check again.
	if !resource.IsDeploymentReady(deploy) {
		return requeueAfter(requeueDuration)
	}

	s.instance.RemoveCondition(v1alpha1.ConditionTypeDeploymentFailure)
	return nextState(sFnUpdateFinalStatus)
}

// availableConditionMessage returns the Message field of the Available
// DeploymentCondition, or the default message when it is empty.
func availableConditionMessage(deploy *appsv1.Deployment) string {
	for _, cond := range deploy.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable && cond.Message != "" {
			return cond.Message
		}
	}
	return "registry deployment is not available"
}
