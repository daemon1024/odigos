package migrations

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/go-logr/logr"
	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testNs = "odigos-system"

func deploymentCM(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: k8sconsts.OdigosDeploymentConfigMapName, Namespace: testNs},
		Data:       data,
	}
}

func ic(ns, name string, distros ...string) *odigosv1.InstrumentationConfig {
	containers := make([]odigosv1.ContainerAgentConfig, 0, len(distros))
	for i, d := range distros {
		containers = append(containers, odigosv1.ContainerAgentConfig{ContainerName: string(rune('a' + i)), OtelDistroName: d})
	}
	return &odigosv1.InstrumentationConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       odigosv1.InstrumentationConfigSpec{Containers: containers},
	}
}

func run(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, odigosv1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	PinPythonEnterpriseWorkloads(context.Background(), c, logr.Discard(), testNs, "v1.2.3")
	return c
}

func getRecord(t *testing.T, c client.Client) Record {
	t.Helper()
	var cm corev1.ConfigMap
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: testNs, Name: k8sconsts.OdigosDeploymentConfigMapName}, &cm))
	var record Record
	require.NoError(t, json.Unmarshal([]byte(cm.Data[k8sconsts.OdigosDeploymentConfigMapPythonEbpfDefaultMigrationKey]), &record))
	return record
}

func getRule(c client.Client) (*odigosv1.InstrumentationRule, error) {
	var rule odigosv1.InstrumentationRule
	err := c.Get(context.Background(), types.NamespacedName{Namespace: testNs, Name: PythonEnterpriseRuleName}, &rule)
	return &rule, err
}

func TestPinsOnlyPythonEnterpriseWorkloads(t *testing.T) {
	c := run(t,
		deploymentCM(map[string]string{"odigos-deployment-id": "id"}),
		ic("shop", "deployment-inventory", "python-enterprise"),
		ic("legacy", "statefulset-worker", "python-enterprise3.8"),
		ic("shop", "deployment-frontend", "java-enterprise", "python-enterprise"),
		ic("shop", "deployment-new", "python-ebpf"),
		ic("shop", "deployment-api", "nodejs-enterprise"),
	)

	rule, err := getRule(c)
	require.NoError(t, err)
	assert.Equal(t, []k8sconsts.PodWorkload{
		{Namespace: "legacy", Kind: k8sconsts.WorkloadKindStatefulSet, Name: "worker"},
		{Namespace: "shop", Kind: k8sconsts.WorkloadKindDeployment, Name: "frontend"},
		{Namespace: "shop", Kind: k8sconsts.WorkloadKindDeployment, Name: "inventory"},
	}, rule.Spec.Scopes.Sources)
	assert.Equal(t, []string{"python-enterprise"}, rule.Spec.OtelDistros.OtelDistroNames)
	assert.NotEmpty(t, rule.Spec.Notes)

	record := getRecord(t, c)
	assert.True(t, record.Completed)
	assert.Equal(t, "v1.2.3", record.OdigosVersion)
}

func TestFreshInstallCompletesWithoutRule(t *testing.T) {
	c := run(t, deploymentCM(nil), ic("shop", "deployment-new", "python-ebpf"))

	_, err := getRule(c)
	assert.True(t, apierrors.IsNotFound(err))
	assert.True(t, getRecord(t, c).Completed)
}

func TestSkipsWhenCompleted(t *testing.T) {
	done, err := json.Marshal(Record{Completed: true})
	require.NoError(t, err)
	c := run(t,
		deploymentCM(map[string]string{k8sconsts.OdigosDeploymentConfigMapPythonEbpfDefaultMigrationKey: string(done)}),
		ic("shop", "deployment-inventory", "python-enterprise"),
	)

	_, err = getRule(c)
	assert.True(t, apierrors.IsNotFound(err))
}

func TestRerunsAfterFailure(t *testing.T) {
	failed, err := json.Marshal(Record{Error: "boom"})
	require.NoError(t, err)
	c := run(t,
		deploymentCM(map[string]string{k8sconsts.OdigosDeploymentConfigMapPythonEbpfDefaultMigrationKey: string(failed)}),
		ic("shop", "deployment-inventory", "python-enterprise"),
	)

	_, err = getRule(c)
	require.NoError(t, err)
	record := getRecord(t, c)
	assert.True(t, record.Completed)
	assert.Empty(t, record.Error)
}

func TestExistingRuleIsKept(t *testing.T) {
	existing := &odigosv1.InstrumentationRule{
		ObjectMeta: metav1.ObjectMeta{Name: PythonEnterpriseRuleName, Namespace: testNs},
		Spec:       odigosv1.InstrumentationRuleSpec{RuleName: "edited by user"},
	}
	c := run(t, deploymentCM(nil), existing, ic("shop", "deployment-inventory", "python-enterprise"))

	rule, err := getRule(c)
	require.NoError(t, err)
	assert.Equal(t, "edited by user", rule.Spec.RuleName)
	assert.True(t, getRecord(t, c).Completed)
}
