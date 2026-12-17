package registry

import (
	"context"
	"testing"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	networkingv1beta1 "istio.io/api/networking/v1beta1"
	"istio.io/client-go/pkg/apis/networking/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestExternalAccessResolver_Do(t *testing.T) {
	testScheme := runtime.NewScheme()
	testScheme.AddKnownTypes(v1beta1.SchemeGroupVersion, &v1beta1.Gateway{})

	t.Run("return resolved access based on kyma gateway", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(&v1beta1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kyma-gateway",
				Namespace: "kyma-system",
			},
			Spec: networkingv1beta1.Gateway{
				Servers: []*networkingv1beta1.Server{
					{
						Hosts: []string{"*.cluster.local"},
					},
				},
			},
		}).Build()

		ear := &externalAccessResolver{
			defaultKymaGatewayHostPrefix: "test-prefix",
		}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{})
		require.NoError(t, err)
		require.Equal(t, &ResolvedAccess{
			Gateway: "kyma-system/kyma-gateway",
			Host:    "test-prefix.cluster.local",
		}, got)
	})

	t.Run("return resolved access based on kyma gateway and custom host", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(&v1beta1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kyma-gateway",
				Namespace: "kyma-system",
			},
			Spec: networkingv1beta1.Gateway{
				Servers: []*networkingv1beta1.Server{
					{
						Hosts: []string{"*.cluster.local"},
					},
				},
			},
		}).Build()

		ear := &externalAccessResolver{
			defaultKymaGatewayHostPrefix: "test-prefix",
		}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{
			Host: ptr.To("registry.cluster.local"),
		})
		require.NoError(t, err)
		require.Equal(t, &ResolvedAccess{
			Gateway: "kyma-system/kyma-gateway",
			Host:    "registry.cluster.local",
		}, got)
	})

	t.Run("reject custom gateway that is not the default kyma gateway", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(&v1beta1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "custom-gateway",
				Namespace: "kyma-system",
			},
			Spec: networkingv1beta1.Gateway{
				Servers: []*networkingv1beta1.Server{
					{
						Hosts: []string{"*.cluster.local"},
					},
				},
			},
		}).Build()

		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{
			Gateway: ptr.To("kyma-system/custom-gateway"),
			Host:    ptr.To("registry.cluster.custom"),
		})
		require.ErrorContains(t, err, "gateway 'kyma-system/custom-gateway' is not allowed")
		require.Nil(t, got)
	})

	t.Run("accept explicit default kyma gateway with custom host", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).WithObjects(&v1beta1.Gateway{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kyma-gateway",
				Namespace: "kyma-system",
			},
			Spec: networkingv1beta1.Gateway{
				Servers: []*networkingv1beta1.Server{
					{
						Hosts: []string{"*.cluster.local"},
					},
				},
			},
		}).Build()

		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{
			Gateway: ptr.To("kyma-system/kyma-gateway"),
			Host:    ptr.To("registry.cluster.local"),
		})
		require.NoError(t, err)
		require.Equal(t, &ResolvedAccess{
			Gateway: "kyma-system/kyma-gateway",
			Host:    "registry.cluster.local",
		}, got)
	})

	t.Run("return error when host is empty with custom gateway", func(t *testing.T) {
		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), nil, v1alpha1.ExternalAccess{
			Gateway: ptr.To("kyma-system/custom-gateway"),
			Host:    nil,
		})
		require.ErrorContains(t, err, "failed to resolve custom gateway because host is empty")
		require.Nil(t, got)
	})

	t.Run("return previously resolved access", func(t *testing.T) {
		ear := &externalAccessResolver{
			resolvedAccess: &ResolvedAccess{
				Gateway: "default/gateway",
				Host:    "test-resolved-address",
			},
		}

		got, err := ear.Do(context.Background(), nil, v1alpha1.ExternalAccess{})
		require.NoError(t, err)
		require.Equal(t, &ResolvedAccess{
			Gateway: "default/gateway",
			Host:    "test-resolved-address",
		}, got)
	})

	t.Run("return error when gateway not found", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).Build()
		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{})
		require.ErrorContains(t, err, "gatewaies.networking.istio.io \"kyma-gateway\" not found")
		require.Nil(t, got)
	})

	t.Run("return error when custom gateway not found", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).Build()
		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{
			Gateway: ptr.To("kyma-system/kyma-gateway"),
			Host:    ptr.To("test-resolved-address"),
		})
		require.ErrorContains(t, err, "gateway 'kyma-system/kyma-gateway' not found")
		require.Nil(t, got)
	})

	t.Run("return error when gateway is in wrong format", func(t *testing.T) {
		client := fake.NewClientBuilder().WithScheme(testScheme).Build()
		ear := &externalAccessResolver{}

		got, err := ear.Do(context.Background(), client, v1alpha1.ExternalAccess{
			Gateway: ptr.To("g/gateway/gateway/s"),
			Host:    ptr.To("test-resolved-address"),
		})
		require.ErrorContains(t, err, "gateway 'g/gateway/gateway/s' is in wrong format")
		require.Nil(t, got)
	})

	t.Run("return previously resolved error", func(t *testing.T) {
		ear := &externalAccessResolver{
			resolvedError: errors.New("test-error"),
		}

		got, err := ear.Do(context.Background(), nil, v1alpha1.ExternalAccess{})
		require.ErrorContains(t, err, "test-error")
		require.Nil(t, got)
	})
}
