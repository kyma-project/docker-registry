package controllers

import (
	"context"
	"fmt"
	"time"

	"github.com/kyma-project/docker-registry/components/operator/api/v1alpha1"
	"github.com/kyma-project/docker-registry/components/operator/internal/registry"
	"github.com/kyma-project/manager-toolkit/installation/base/resource"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	gomegatypes "github.com/onsi/gomega/types"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	pvcProtectionFinalizer = "kubernetes.io/pvc-protection"
	registryPVCName        = "dockerregistry"
)

type conditionMatcher struct {
	expectedState           v1alpha1.State
	expectedConditionStatus metav1.ConditionStatus
}

func ConditionTrueMatcher() gomegatypes.GomegaMatcher {
	return &conditionMatcher{
		expectedState:           v1alpha1.StateReady,
		expectedConditionStatus: metav1.ConditionTrue,
	}
}

func (matcher *conditionMatcher) Match(actual interface{}) (success bool, err error) {
	status, ok := actual.(v1alpha1.DockerRegistryStatus)
	if !ok {
		return false, fmt.Errorf("ConditionMatcher matcher expects an v1alpha1.DockerRegistryStatus")
	}

	if status.State != matcher.expectedState {
		return false, nil
	}

	for _, condition := range status.Conditions {
		if condition.Status != matcher.expectedConditionStatus {
			return false, nil
		}
	}

	return true, nil
}

func (matcher *conditionMatcher) FailureMessage(actual interface{}) (message string) {
	return fmt.Sprintf("Expected\n\t%#v\nto be in %s state with all %s conditions",
		actual, matcher.expectedState, matcher.expectedConditionStatus)
}

func (matcher *conditionMatcher) NegatedFailureMessage(actual interface{}) (message string) {
	return fmt.Sprintf("Expected\n\t%#v\nto be in %s state with all %s conditions",
		actual, matcher.expectedState, matcher.expectedConditionStatus)
}

type testHelper struct {
	ctx           context.Context
	namespaceName string
}

func (h *testHelper) updateDeploymentStatus(deploymentName string) {
	By(fmt.Sprintf("Updating deployment status: %s", deploymentName))
	var deployment appsv1.Deployment
	Eventually(h.getKubernetesObjectFunc(deploymentName, &deployment)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 30).
		Should(BeTrue())

	deployment.Status.Conditions = []appsv1.DeploymentCondition{
		{
			Type:    appsv1.DeploymentAvailable,
			Status:  corev1.ConditionTrue,
			Reason:  resource.MinimumReplicasAvailableReason,
			Message: "test-message",
		},
		{
			Type:    appsv1.DeploymentProgressing,
			Status:  corev1.ConditionTrue,
			Reason:  resource.NewRSAvailableReason,
			Message: "test-message",
		},
	}
	deployment.Status.ObservedGeneration = deployment.Generation
	deployment.Status.UnavailableReplicas = 0
	Expect(k8sClient.Status().Update(h.ctx, &deployment)).To(Succeed())

	By(fmt.Sprintf("Deployment status updated: %s", deploymentName))
}

// setDeploymentAvailable sets the Available condition on the managed Deployment to either
// True (available) or False (unavailable). envtest has no kube-controller-manager, so conditions
// do not update on their own and must be set explicitly by the test.
// When available=true the helper also sets the Progressing condition and clears UnavailableReplicas
// so that sFnVerifyResources (chart.Verify / IsDeploymentReady) also passes.
// When available=false the helper clears the conditions so that sFnVerifyResources sees the
// deployment as not ready and sFnCheckDeploymentHealth can observe the failure.
func (h *testHelper) setDeploymentAvailable(available bool) {
	By(fmt.Sprintf("Setting deployment Available=%v: %s", available, registry.DeploymentName))
	var deployment appsv1.Deployment
	Eventually(h.getKubernetesObjectFunc(registry.DeploymentName, &deployment)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 30).
		Should(BeTrue())

	if available {
		deployment.Status.Conditions = []appsv1.DeploymentCondition{
			{
				Type:    appsv1.DeploymentAvailable,
				Status:  corev1.ConditionTrue,
				Reason:  resource.MinimumReplicasAvailableReason,
				Message: "test-message",
			},
			{
				Type:    appsv1.DeploymentProgressing,
				Status:  corev1.ConditionTrue,
				Reason:  resource.NewRSAvailableReason,
				Message: "test-message",
			},
		}
		deployment.Status.ObservedGeneration = deployment.Generation
		deployment.Status.UnavailableReplicas = 0
	} else {
		deployment.Status.Conditions = []appsv1.DeploymentCondition{
			{
				Type:    appsv1.DeploymentAvailable,
				Status:  corev1.ConditionFalse,
				Reason:  "MinimumReplicasUnavailable",
				Message: "deployment unavailable",
			},
		}
		deployment.Status.UnavailableReplicas = 1
	}

	Expect(k8sClient.Status().Update(h.ctx, &deployment)).To(Succeed())
	By(fmt.Sprintf("Deployment Available set to %v: %s", available, registry.DeploymentName))
}

// triggerReconcile increments the DockerRegistry CR's generation by toggling a no-op spec field.
// This is required because NoStatusChangePredicate filters annotation-only updates (they look like
// status changes to the predicate: same generation, different ResourceVersion). A spec change
// increments the generation and reliably enqueues a fresh reconcile.
//
// Replicas is used rather than Logging.AccessLogEnabled: both produce a spec change that bumps the
// CR generation, but Replicas toggling between nil and an explicit 1 (the chart default) leaves the
// Deployment spec unchanged. AccessLogEnabled changes the rollme pod annotation, which modifies the
// Deployment spec and increments its Generation, breaking IsDeploymentReady's
// Generation==ObservedGeneration check in envtest (where kube-controller-manager does not run to
// update ObservedGeneration automatically).
func (h *testHelper) triggerReconcile(crName string) {
	By(fmt.Sprintf("Triggering reconcile for CR: %s", crName))
	var dockerRegistry v1alpha1.DockerRegistry
	Eventually(h.getKubernetesObjectFunc(crName, &dockerRegistry)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	// Toggle Replicas between nil (chart default: 1) and explicit 1 to produce a spec change
	// without altering any chart-rendered resource. The Deployment spec stays identical on both
	// sides of the toggle so its Generation is not incremented.
	if dockerRegistry.Spec.Replicas == nil {
		dockerRegistry.Spec.Replicas = ptr.To(int32(1))
	} else {
		dockerRegistry.Spec.Replicas = nil
	}
	Expect(k8sClient.Update(h.ctx, &dockerRegistry)).To(Succeed())
	By(fmt.Sprintf("Reconcile triggered for CR: %s", crName))
}

func (h *testHelper) createDockerRegistry(crName string, spec v1alpha1.DockerRegistrySpec) {
	By(fmt.Sprintf("Creating cr: %s", crName))
	dockerRegistry := v1alpha1.DockerRegistry{
		ObjectMeta: metav1.ObjectMeta{
			Name:      crName,
			Namespace: h.namespaceName,
			Labels: map[string]string{
				"operator.kyma-project.io/kyma-name": "test",
			},
		},
		Spec: spec,
	}
	Expect(k8sClient.Create(h.ctx, &dockerRegistry)).To(Succeed())
	By(fmt.Sprintf("Crd created: %s", crName))
}

func (h *testHelper) createNamespace() {
	By(fmt.Sprintf("Creating namespace: %s", h.namespaceName))
	namespace := corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: h.namespaceName,
		},
	}
	Expect(k8sClient.Create(h.ctx, &namespace)).To(Succeed())
	By(fmt.Sprintf("Namespace created: %s", h.namespaceName))
}

// ensureNamespace creates the namespace if it does not already exist.
// Use this when the namespace may have been created by an earlier test spec
// (e.g. when two specs share the same namespace for watch-scoping reasons).
func (h *testHelper) ensureNamespace() {
	By(fmt.Sprintf("Ensuring namespace exists: %s", h.namespaceName))
	namespace := corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: h.namespaceName,
		},
	}
	err := k8sClient.Create(h.ctx, &namespace)
	Expect(client.IgnoreAlreadyExists(err)).To(Succeed())
	By(fmt.Sprintf("Namespace ready: %s", h.namespaceName))
}

func (h *testHelper) getKubernetesObjectFunc(objectName string, obj client.Object) func() (bool, error) {
	return func() (bool, error) {
		return h.getKubernetesObject(objectName, obj)
	}
}

func (h *testHelper) kubernetesObjectIsGoneFunc(objectName string, obj client.Object) func() (bool, error) {
	return func() (bool, error) {
		found, err := h.getKubernetesObject(objectName, obj)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return !found, nil
	}
}

// releasePVCProtectionFinalizer stands in for the kube-controller-manager, which envtest does
// not run. The API server adds kubernetes.io/pvc-protection on creation and nothing here would
// ever release it, so the chart uninstall could never finish.
func (h *testHelper) releasePVCProtectionFinalizer(pvcName string) {
	By(fmt.Sprintf("Releasing pvc-protection finalizer: %s", pvcName))
	var pvc corev1.PersistentVolumeClaim
	Eventually(func() (bool, error) {
		found, err := h.getKubernetesObject(pvcName, &pvc)
		if err != nil {
			return false, err
		}
		return found && !pvc.GetDeletionTimestamp().IsZero(), nil
	}).
		WithPolling(time.Second).
		WithTimeout(time.Second * 30).
		Should(BeTrue())

	Expect(controllerutil.RemoveFinalizer(&pvc, pvcProtectionFinalizer)).To(BeTrue())
	Expect(k8sClient.Update(h.ctx, &pvc)).To(Succeed())
}

func (h *testHelper) addFinalizerToSecret(secretName, finalizer string) {
	By(fmt.Sprintf("Adding finalizer %s to secret: %s", finalizer, secretName))
	var secret corev1.Secret
	Eventually(h.getKubernetesObjectFunc(secretName, &secret)).
		WithPolling(time.Second * 2).
		WithTimeout(time.Second * 10).
		Should(BeTrue())

	controllerutil.AddFinalizer(&secret, finalizer)
	Expect(k8sClient.Update(h.ctx, &secret)).To(Succeed())
}

func (h *testHelper) getKubernetesObject(objectName string, obj client.Object) (bool, error) {
	key := types.NamespacedName{
		Name:      objectName,
		Namespace: h.namespaceName,
	}

	err := k8sClient.Get(h.ctx, key, obj)
	if err != nil {
		return false, err
	}
	return true, err
}

func (h *testHelper) listKubernetesObjectFunc(list client.ObjectList) func() (bool, error) {
	return func() (bool, error) {
		return h.listKubernetesObject(list)
	}
}

func (h *testHelper) listKubernetesObject(list client.ObjectList) (bool, error) {
	opts := client.ListOptions{
		Namespace: h.namespaceName,
	}

	err := k8sClient.List(h.ctx, list, &opts)
	if err != nil {
		return false, err
	}
	return true, err
}

func (h *testHelper) getDockerRegistryStatusFunc(name, deploymentName string) func() (v1alpha1.DockerRegistryStatus, error) {
	return func() (v1alpha1.DockerRegistryStatus, error) {
		// we have to update deployment status manually
		h.updateDeploymentStatus(deploymentName)

		return h.getDockerRegistryStatus(name)
	}
}

func (h *testHelper) getDockerRegistryStatus(name string) (v1alpha1.DockerRegistryStatus, error) {
	var dockerRegistry v1alpha1.DockerRegistry
	key := types.NamespacedName{
		Name:      name,
		Namespace: h.namespaceName,
	}
	err := k8sClient.Get(h.ctx, key, &dockerRegistry)
	if err != nil {
		return v1alpha1.DockerRegistryStatus{}, err
	}
	return dockerRegistry.Status, nil
}

type dockerRegistryData struct {
	EventPublisherProxyURL *string
	TraceCollectorURL      *string
	EnableInternal         *bool
	registrySecretData
}

type registrySecretData struct {
	Username        *string
	Password        *string
	ServerAddress   *string
	RegistryAddress *string
}

func (d *registrySecretData) toMap() map[string]string {
	result := map[string]string{}
	if d.Username != nil {
		result["username"] = *d.Username
	}
	if d.Password != nil {
		result["password"] = *d.Password
	}
	if d.ServerAddress != nil {
		result["serverAddress"] = *d.ServerAddress
	}
	if d.RegistryAddress != nil {
		result["registryAddress"] = *d.RegistryAddress
	}
	return result
}

func (h *testHelper) createCheckRegistrySecretFunc(registrySecret string, expected registrySecretData) func() (bool, error) {
	return func() (bool, error) {
		var configurationSecret corev1.Secret

		if ok, err := h.getKubernetesObject(
			registrySecret, &configurationSecret); !ok || err != nil {
			return ok, err
		}
		if err := secretContainsSameValues(
			expected.toMap(), configurationSecret); err != nil {
			return false, err
		}
		if err := secretContainsRequired(configurationSecret); err != nil {
			return false, err
		}
		return true, nil
	}
}

func secretContainsRequired(configurationSecret corev1.Secret) error {
	for _, k := range []string{"username", "password", "pullRegAddr", "pushRegAddr", ".dockerconfigjson"} {
		_, ok := configurationSecret.Data[k]
		if !ok {
			return fmt.Errorf("values not propagated (%s is required)", k)
		}
	}
	return nil
}

func secretContainsSameValues(expected map[string]string, configurationSecret corev1.Secret) error {
	for k, expectedV := range expected {
		v, okV := configurationSecret.Data[k]
		if okV == false {
			return fmt.Errorf("values not propagated (%s: nil != %s )", k, expectedV)
		}
		if expectedV != string(v) {
			return fmt.Errorf("values not propagated (%s: %s != %s )", k, string(v), expectedV)
		}
	}
	return nil
}
