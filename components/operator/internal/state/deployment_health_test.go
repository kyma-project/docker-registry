package state

import (
	"context"
	"testing"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/kyma-project/manager-toolkit/installation/base/resource"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func deployWithAvailable(status corev1.ConditionStatus) *appsv1.Deployment {
	return &appsv1.Deployment{
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:   appsv1.DeploymentAvailable,
					Status: status,
				},
			},
		},
	}
}

func Test_deploymentAvailable(t *testing.T) {
	cases := []struct {
		name string
		in   *appsv1.Deployment
		want bool
	}{
		{"available true", deployWithAvailable(corev1.ConditionTrue), true},
		{"available false", deployWithAvailable(corev1.ConditionFalse), false},
		{"available unknown", deployWithAvailable(corev1.ConditionUnknown), false},
		{"no conditions", &appsv1.Deployment{}, false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, c.want, deploymentAvailable(c.in))
		})
	}
}

func Test_sFnCheckDeploymentHealth(t *testing.T) {
	const (
		instanceNamespace = "test-ns"
		deployName        = "dockerregistry"
	)

	newInstance := func() v1alpha1.DockerRegistry {
		return v1alpha1.DockerRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test",
				Namespace: instanceNamespace,
			},
			Status: v1alpha1.DockerRegistryStatus{
				State: v1alpha1.StateReady,
			},
		}
	}

	// newInstalledInstance returns a CR that has the Installed condition True,
	// simulating a CR that has previously reached a healthy installed state.
	newInstalledInstance := func() v1alpha1.DockerRegistry {
		inst := newInstance()
		inst.UpdateConditionTrue(
			v1alpha1.ConditionTypeInstalled,
			v1alpha1.ConditionReasonInstalled,
			"x",
		)
		return inst
	}

	t.Run("deployment present and not available - stops with StateError and DeploymentFailure condition", func(t *testing.T) {
		failMsg := "not enough replicas"
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      deployName,
				Namespace: instanceNamespace,
			},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{
					{
						Type:    appsv1.DeploymentAvailable,
						Status:  corev1.ConditionFalse,
						Message: failMsg,
					},
				},
			},
		}

		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deploy).Build()

		s := &systemState{
			instance: newInstalledInstance(),
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, result)
		require.Nil(t, next)
		require.Equal(t, v1alpha1.StateError, s.instance.Status.State)
		requireContainsCondition(t, s.instance.Status,
			v1alpha1.ConditionTypeDeploymentFailure,
			metav1.ConditionTrue,
			v1alpha1.ConditionReasonDeploymentReplicaFailure,
			failMsg,
		)
	})

	t.Run("deployment present and not available but not yet installed - requeues without error", func(t *testing.T) {
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      deployName,
				Namespace: instanceNamespace,
			},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{
					{
						Type:    appsv1.DeploymentAvailable,
						Status:  corev1.ConditionFalse,
						Message: "still starting",
					},
				},
			},
		}

		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deploy).Build()

		s := &systemState{
			instance: newInstance(), // Installed condition NOT set
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, next)
		_, expectedResult, _ := requeueAfter(requeueDuration)
		require.Equal(t, expectedResult, result)
		require.NotEqual(t, v1alpha1.StateError, s.instance.Status.State)
		for _, cond := range s.instance.Status.Conditions {
			require.NotEqual(t, string(v1alpha1.ConditionTypeDeploymentFailure), cond.Type)
		}
	})

	t.Run("deployment present and available - routes to sFnUpdateFinalStatus and removes DeploymentFailure", func(t *testing.T) {
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      deployName,
				Namespace: instanceNamespace,
			},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{
					{
						Type:   appsv1.DeploymentAvailable,
						Status: corev1.ConditionTrue,
						Reason: resource.MinimumReplicasAvailableReason,
					},
					{
						Type:   appsv1.DeploymentProgressing,
						Status: corev1.ConditionTrue,
						Reason: resource.NewRSAvailableReason,
					},
				},
				ObservedGeneration:  0, // matches ObjectMeta.Generation (zero-value)
				UnavailableReplicas: 0,
			},
		}

		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deploy).Build()

		instance := newInstance()
		instance.Status.Conditions = []metav1.Condition{
			{
				Type:   string(v1alpha1.ConditionTypeDeploymentFailure),
				Status: metav1.ConditionTrue,
				Reason: string(v1alpha1.ConditionReasonDeploymentReplicaFailure),
			},
		}

		s := &systemState{
			instance: instance,
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, result)
		requireEqualFunc(t, sFnUpdateFinalStatus, next)

		// DeploymentFailure condition must be absent
		for _, cond := range s.instance.Status.Conditions {
			require.NotEqual(t, string(v1alpha1.ConditionTypeDeploymentFailure), cond.Type)
		}
	})

	t.Run("deployment Available=True but not fully ready (mid-rollout, UnavailableReplicas=1) - requeues, no error, no Ready", func(t *testing.T) {
		// Simulates a rolling update: Available=True (minimum replicas up) but
		// UnavailableReplicas>0 means the new replica set is not yet fully up.
		// IsDeploymentReady returns false. The CR must NOT be flipped to Ready
		// and must NOT receive a DeploymentFailure condition.
		deploy := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      deployName,
				Namespace: instanceNamespace,
			},
			Status: appsv1.DeploymentStatus{
				Conditions: []appsv1.DeploymentCondition{
					{
						Type:   appsv1.DeploymentAvailable,
						Status: corev1.ConditionTrue,
						Reason: resource.MinimumReplicasAvailableReason,
					},
					// Progressing is present but Reason is not yet NewReplicaSetAvailable
					{
						Type:   appsv1.DeploymentProgressing,
						Status: corev1.ConditionTrue,
						Reason: "ReplicaSetUpdated",
					},
				},
				ObservedGeneration:  0,
				UnavailableReplicas: 1,
			},
		}

		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(deploy).Build()

		s := &systemState{
			instance: newInstalledInstance(),
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, next)
		_, expectedResult, _ := requeueAfter(requeueDuration)
		require.Equal(t, expectedResult, result)
		require.NotEqual(t, v1alpha1.StateError, s.instance.Status.State)
		for _, cond := range s.instance.Status.Conditions {
			require.NotEqual(t, string(v1alpha1.ConditionTypeDeploymentFailure), cond.Type)
		}
	})

	t.Run("deployment absent and previously installed - stops with StateError and DeploymentFailure condition", func(t *testing.T) {
		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		s := &systemState{
			instance: newInstalledInstance(),
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, result)
		require.Nil(t, next)
		require.Equal(t, v1alpha1.StateError, s.instance.Status.State)
		requireContainsCondition(t, s.instance.Status,
			v1alpha1.ConditionTypeDeploymentFailure,
			metav1.ConditionTrue,
			v1alpha1.ConditionReasonDeploymentReplicaFailure,
			"registry deployment not found",
		)
	})

	t.Run("deployment absent and not yet installed - requeues without error", func(t *testing.T) {
		scheme := fake.NewClientBuilder().Build().Scheme()
		_ = appsv1.AddToScheme(scheme)
		fakeClient := fake.NewClientBuilder().WithScheme(scheme).Build()

		s := &systemState{
			instance: newInstance(), // Installed condition NOT set
		}
		r := &reconciler{
			k8s: k8s{
				client: fakeClient,
			},
		}

		next, result, err := sFnCheckDeploymentHealth(context.Background(), r, s)
		require.Nil(t, err)
		require.Nil(t, next)
		_, expectedResult, _ := requeueAfter(requeueDuration)
		require.Equal(t, expectedResult, result)
		require.NotEqual(t, v1alpha1.StateError, s.instance.Status.State)
		for _, cond := range s.instance.Status.Conditions {
			require.NotEqual(t, string(v1alpha1.ConditionTypeDeploymentFailure), cond.Type)
		}
	})
}
