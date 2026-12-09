package controllers

import (
	"context"
	"testing"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func Test_mapDeploymentToDockerRegistryCRs(t *testing.T) {
	require.NoError(t, v1alpha1.AddToScheme(scheme.Scheme))

	t.Run("enqueues all CRs in the deployment's namespace", func(t *testing.T) {
		cr1 := &v1alpha1.DockerRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "registry-one",
				Namespace: "docker-registry",
			},
		}
		cr2 := &v1alpha1.DockerRegistry{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "registry-two",
				Namespace: "docker-registry",
			},
		}
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "dockerregistry",
				Namespace: "docker-registry",
			},
		}

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme.Scheme).
			WithObjects(cr1, cr2).
			Build()

		sr := &dockerRegistryReconciler{
			client: fakeClient,
			log:    zap.NewNop().Sugar(),
		}

		requests := sr.mapDeploymentToDockerRegistryCRs(context.Background(), deployment)

		require.Len(t, requests, 2)
		names := []string{requests[0].Name, requests[1].Name}
		require.ElementsMatch(t, names, []string{"registry-one", "registry-two"})
		require.Equal(t, "docker-registry", requests[0].Namespace)
		require.Equal(t, "docker-registry", requests[1].Namespace)
	})

	t.Run("returns empty slice when no CRs in namespace", func(t *testing.T) {
		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "some-deployment",
				Namespace: "other-namespace",
			},
		}

		fakeClient := fake.NewClientBuilder().
			WithScheme(scheme.Scheme).
			Build()

		sr := &dockerRegistryReconciler{
			client: fakeClient,
			log:    zap.NewNop().Sugar(),
		}

		requests := sr.mapDeploymentToDockerRegistryCRs(context.Background(), deployment)

		require.Empty(t, requests)
	})
}
