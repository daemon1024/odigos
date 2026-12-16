package sourceinstrumentation_test

import (
	"context"

	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	k8sconsts "github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/consts"
	"github.com/odigos-io/odigos/instrumentor/internal/testutil"
)

var _ = Describe("Cluster Source", func() {
	ctx := context.Background()
	var namespace *corev1.Namespace
	var deployment *appsv1.Deployment
	var clusterSource *odigosv1.Source
	var instrumentationConfig *odigosv1.InstrumentationConfig

	newClusterSource := func() *odigosv1.Source {
		return &odigosv1.Source{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-cluster",
				Namespace: consts.DefaultOdigosNamespace,
				Labels: map[string]string{
					k8sconsts.WorkloadNameLabel:      "test-cluster",
					k8sconsts.WorkloadNamespaceLabel: consts.DefaultOdigosNamespace,
					k8sconsts.WorkloadKindLabel:      string(k8sconsts.WorkloadKindCluster),
				},
				Finalizers: []string{k8sconsts.SourceInstrumentationFinalizer},
			},
			Spec: odigosv1.SourceSpec{
				Workload: k8sconsts.PodWorkload{
					Name:      "test-cluster",
					Namespace: consts.DefaultOdigosNamespace,
					Kind:      k8sconsts.WorkloadKindCluster,
				},
			},
		}
	}

	setIgnoredNamespaces := func(configYaml string) {
		effectiveConfig := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: consts.OdigosEffectiveConfigName, Namespace: consts.DefaultOdigosNamespace},
		}
		_, err := controllerutil.CreateOrUpdate(ctx, k8sClient, effectiveConfig, func() error {
			effectiveConfig.Data = map[string]string{consts.OdigosConfigurationFileName: configYaml}
			return nil
		})
		Expect(err).ShouldNot(HaveOccurred())
	}

	BeforeEach(func() {
		err := k8sClient.Create(ctx, testutil.NewOdigosSystemNamespace())
		Expect(client.IgnoreAlreadyExists(err)).Should(Succeed())
		setIgnoredNamespaces("")

		namespace = testutil.NewMockNamespace()
		Expect(k8sClient.Create(ctx, namespace)).Should(Succeed())

		deployment = testutil.NewMockTestDeployment(namespace, "test-deployment")
		Expect(k8sClient.Create(ctx, deployment)).Should(Succeed())

		instrumentationConfig = testutil.NewMockInstrumentationConfig(deployment)

		clusterSource = newClusterSource()
		Expect(k8sClient.Create(ctx, clusterSource)).Should(Succeed())
	})

	// A cluster Source instruments the namespaces of every other spec in the suite, so it must not outlive its spec.
	AfterEach(func() {
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, clusterSource))).Should(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(clusterSource), &odigosv1.Source{})
			return apierrors.IsNotFound(err)
		}, "10s", "250ms").Should(BeTrue())
	})

	It("Creates an InstrumentationConfig for a workload that has no Source in its namespace", func() {
		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, instrumentationConfig)
	})

	It("Creates an InstrumentationConfig for a workload in a namespace created later", func() {
		laterNamespace := testutil.NewMockNamespace()
		Expect(k8sClient.Create(ctx, laterNamespace)).Should(Succeed())
		laterDeployment := testutil.NewMockTestDeployment(laterNamespace, "later-deployment")
		Expect(k8sClient.Create(ctx, laterDeployment)).Should(Succeed())

		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, testutil.NewMockInstrumentationConfig(laterDeployment))
	})

	It("Deletes the InstrumentationConfig when the cluster Source is deleted", func() {
		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, instrumentationConfig)

		Expect(k8sClient.Delete(ctx, clusterSource)).Should(Succeed())
		testutil.AssertInstrumentationConfigDeleted(ctx, k8sClient, instrumentationConfig)
	})

	It("Deletes the InstrumentationConfig when the namespace is added to ignoredNamespaces", func() {
		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, instrumentationConfig)

		setIgnoredNamespaces("ignoredNamespaces:\n  - " + namespace.Name + "\n")
		testutil.AssertInstrumentationConfigDeleted(ctx, k8sClient, instrumentationConfig)
	})

	It("Deletes the InstrumentationConfig when the namespace gets a disabled namespace Source", func() {
		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, instrumentationConfig)

		Expect(k8sClient.Create(ctx, testutil.NewMockSource(namespace, true))).Should(Succeed())
		testutil.AssertInstrumentationConfigDeleted(ctx, k8sClient, instrumentationConfig)
	})

	It("Keeps the InstrumentationConfig of a workload with its own Source when the cluster Source is deleted", func() {
		Expect(k8sClient.Create(ctx, testutil.NewMockSource(deployment, false))).Should(Succeed())
		testutil.AssertInstrumentationConfigCreated(ctx, k8sClient, instrumentationConfig)

		Expect(k8sClient.Delete(ctx, clusterSource)).Should(Succeed())
		testutil.AssertInstrumentationConfigRetained(ctx, k8sClient, instrumentationConfig)
	})
})
