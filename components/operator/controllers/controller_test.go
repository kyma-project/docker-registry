package controllers

import (
	"context"
	"time"

	"github.com/kyma-project/docker-registry/components/operator/internal/registry"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

var _ = Describe("DockerRegistry controller", func() {
	Context("When creating fresh instance", func() {
		const (
			namespaceName  = "docker-registry"
			crName         = "cr-test"
			deploymentName = "dockerregistry"
			registrySecret = registry.InternalAccessSecretName
		)

		var (
			defaultData = dockerRegistryData{
				TraceCollectorURL: ptr.To[string](v1alpha1.EndpointDisabled),
				EnableInternal:    ptr.To[bool](v1alpha1.DefaultEnableInternal),
			}
		)

		It("The status should be Success", func() {
			h := testHelper{
				ctx:           context.Background(),
				namespaceName: namespaceName,
			}
			h.createNamespace()

			{
				emptyData := v1alpha1.DockerRegistrySpec{}
				shouldCreateDockerRegistry(h, crName, deploymentName, emptyData)
				shouldPropagateSpecProperties(h, registrySecret, defaultData)
			}

			shouldDeleteDockerRegistry(h, crName, deploymentName)
		})
	})

	// Context: CR reflects Deployment health both ways.
	// envtest has no kube-controller-manager, so Deployment conditions do not update on their own;
	// the test sets them explicitly via Status().Update().
	Context("When the managed Deployment becomes unavailable", func() {
		const (
			namespaceName  = "docker-registry-health"
			crName         = "cr-health-test"
			deploymentName = "dockerregistry"
		)

		AfterEach(func() {
			// Delete the CR so subsequent Context blocks in this suite are not blocked
			// by the "only one served instance" check in sFnServedFilter. The chart
			// uninstall removes the Deployment, ConfigMap, and other owned resources,
			// but envtest does not run kube-controller-manager so the PVC protection
			// finalizer must be released manually before the chart can finish.
			h := testHelper{ctx: context.Background(), namespaceName: namespaceName}
			var dockerRegistry v1alpha1.DockerRegistry
			if ok, _ := h.getKubernetesObject(crName, &dockerRegistry); !ok {
				return
			}
			h.addFinalizerToSecret(registry.InternalAccessSecretName, registry.ConfigSecretFinalizer)
			Expect(k8sClient.Delete(h.ctx, &dockerRegistry)).To(Succeed())
			h.releasePVCProtectionFinalizer(registryPVCName)
			Eventually(h.kubernetesObjectIsGoneFunc(crName, &v1alpha1.DockerRegistry{})).
				WithPolling(time.Second).
				WithTimeout(time.Second * 60).
				Should(BeTrue())
		})

		It("should track Deployment Available condition both ways", func() {
			h := testHelper{
				ctx:           context.Background(),
				namespaceName: namespaceName,
			}
			h.createNamespace()

			// Install the CR and reach initial Ready state.
			// getDockerRegistryStatusFunc sets the full Deployment status (Available+Progressing=True)
			// on each poll so that sFnVerifyResources and sFnCheckDeploymentHealth both pass.
			h.createDockerRegistry(crName, v1alpha1.DockerRegistrySpec{})
			Eventually(h.getDockerRegistryStatusFunc(crName, deploymentName)).
				WithPolling(time.Second * 2).
				WithTimeout(time.Second * 20).
				Should(ConditionTrueMatcher())

			// === Phase 1: Deployment becomes unavailable ===
			// Set the Available condition to False to simulate a pod disruption.
			// The deployment watcher (scoped to app.kubernetes.io/managed-by=dockerregistry-operator,
			// which sFnApplyResources sets via flagsBuilder.WithManagedByLabel) fires and enqueues the CR.
			// sFnCheckDeploymentHealth reads the Deployment directly and maps Available=False to Error state.
			h.setDeploymentAvailable(deploymentName, false)
			h.triggerReconcile(crName)

			Eventually(func() (v1alpha1.DockerRegistryStatus, error) {
				return h.getDockerRegistryStatus(crName)
			}).WithPolling(time.Second * 2).WithTimeout(time.Second * 20).
				Should(SatisfyAll(
					HaveField("State", v1alpha1.StateError),
					HaveField("Conditions", ContainElement(SatisfyAll(
						HaveField("Type", string(v1alpha1.ConditionTypeDeploymentFailure)),
						HaveField("Status", metav1.ConditionTrue),
					))),
				))

			// === Phase 2: Deployment recovers ===
			// Set Available=True again (with full healthy conditions so sFnVerifyResources also passes).
			// sFnCheckDeploymentHealth removes the DeploymentFailure condition and the FSM returns Ready.
			h.setDeploymentAvailable(deploymentName, true)
			h.triggerReconcile(crName)

			Eventually(func() (v1alpha1.DockerRegistryStatus, error) {
				return h.getDockerRegistryStatus(crName)
			}).WithPolling(time.Second * 2).WithTimeout(time.Second * 20).
				Should(SatisfyAll(
					HaveField("State", v1alpha1.StateReady),
					HaveField("Conditions", Not(ContainElement(
						HaveField("Type", string(v1alpha1.ConditionTypeDeploymentFailure)),
					))),
				))
		})
	})

	// Context: the Deployment watch drives reconciliation without any CR spec change.
	// The watch source (deploymentSource) uses a private cache scoped to namespace
	// "docker-registry" and label app.kubernetes.io/managed-by=dockerregistry-operator.
	// A status-only update to the Deployment must enqueue the CR through that watch
	// (not through the primary For() watch, which uses NoStatusChangePredicate and
	// requires a generation bump). This context proves the watch is wired correctly.
	Context("Deployment watch drives reconciliation without a CR spec change", func() {
		const (
			namespaceName  = "docker-registry"
			crName         = "cr-watch-only-test"
			deploymentName = "dockerregistry"
		)

		It("reacts to Deployment health via the Deployment watch (no CR spec change)", func() {
			h := testHelper{
				ctx:           context.Background(),
				namespaceName: namespaceName,
			}

			// The "docker-registry" namespace is shared with the first test context.
			// ensureNamespace tolerates an already-existing namespace.
			h.ensureNamespace()

			// Install the CR and reach initial Ready state.
			h.createDockerRegistry(crName, v1alpha1.DockerRegistrySpec{})
			Eventually(h.getDockerRegistryStatusFunc(crName, deploymentName)).
				WithPolling(time.Second * 2).
				WithTimeout(time.Second * 20).
				Should(ConditionTrueMatcher())

			// Set Available=False. Do NOT call triggerReconcile — the reconcile must be driven
			// entirely by the Deployment watch firing on the status update.
			h.setDeploymentAvailable(deploymentName, false)

			Eventually(func() (v1alpha1.DockerRegistryStatus, error) {
				return h.getDockerRegistryStatus(crName)
			}).WithPolling(time.Second * 2).WithTimeout(time.Second * 30).
				Should(SatisfyAll(
					HaveField("State", v1alpha1.StateError),
					HaveField("Conditions", ContainElement(SatisfyAll(
						HaveField("Type", string(v1alpha1.ConditionTypeDeploymentFailure)),
						HaveField("Status", metav1.ConditionTrue),
					))),
				))

			// Set Available=True (fully ready). Do NOT call triggerReconcile.
			h.setDeploymentAvailable(deploymentName, true)

			Eventually(func() (v1alpha1.DockerRegistryStatus, error) {
				return h.getDockerRegistryStatus(crName)
			}).WithPolling(time.Second * 2).WithTimeout(time.Second * 30).
				Should(SatisfyAll(
					HaveField("State", v1alpha1.StateReady),
					HaveField("Conditions", Not(ContainElement(
						HaveField("Type", string(v1alpha1.ConditionTypeDeploymentFailure)),
					))),
				))
		})
	})
})

func shouldCreateDockerRegistry(h testHelper, name, deploymentName string, spec v1alpha1.DockerRegistrySpec) {
	// act
	h.createDockerRegistry(name, spec)

	// assert
	Eventually(h.getDockerRegistryStatusFunc(name, deploymentName)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 20).
		Should(ConditionTrueMatcher())
}

func shouldPropagateSpecProperties(h testHelper, registrySecretName string, expected dockerRegistryData) {
	Eventually(h.createCheckRegistrySecretFunc(registrySecretName, expected.registrySecretData)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())
}

func shouldDeleteDockerRegistry(h testHelper, name, deploymentName string) {
	// initial assert
	var deployList appsv1.DeploymentList
	Eventually(h.listKubernetesObjectFunc(&deployList)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	Expect(deployList.Items).To(HaveLen(1))

	// this suite does not register the Secret controller, which mirrors a cluster where it is
	// already gone, so the finalizer it would have added has to be put in place by hand
	h.addFinalizerToSecret(registry.InternalAccessSecretName, registry.ConfigSecretFinalizer)

	// act
	var dockerRegistry v1alpha1.DockerRegistry
	Eventually(h.getKubernetesObjectFunc(name, &dockerRegistry)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	Expect(k8sClient.Delete(h.ctx, &dockerRegistry)).To(Succeed())

	Eventually(h.getKubernetesObjectFunc(name, &dockerRegistry)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	// assert
	Eventually(h.getKubernetesObjectFunc(deploymentName, &appsv1.Deployment{})).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	Eventually(h.kubernetesObjectIsGoneFunc(registry.InternalAccessSecretName, &corev1.Secret{})).
		WithPolling(time.Second).
		WithTimeout(time.Second * 30).
		Should(BeTrue())

	h.releasePVCProtectionFinalizer(registryPVCName)

	Eventually(h.kubernetesObjectIsGoneFunc(name, &v1alpha1.DockerRegistry{})).
		WithPolling(time.Second).
		WithTimeout(time.Second * 30).
		Should(BeTrue())
}
