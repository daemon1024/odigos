package migrations

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/k8sutils/pkg/workload"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	PythonEnterpriseRuleName = "python-enterprise-existing-workloads"
	pythonEnterpriseDistro   = "python-enterprise"
)

var pythonEnterpriseDistros = []string{pythonEnterpriseDistro, "python-enterprise3.8"}

const pythonEnterpriseRuleNotes = "Odigos created this rule automatically during the upgrade that made python-ebpf the default Python agent. " +
	"It keeps the workloads listed here on the python-enterprise agent they used before the upgrade, so their instrumentation does not change. " +
	"New Python workloads use python-ebpf. " +
	"To move a workload to python-ebpf, remove it from this rule. Deleting the rule moves all of the listed workloads to python-ebpf."

// PinPythonEnterpriseWorkloads runs once per cluster, before the controllers start, so that the
// instrumentation configs still show the distro each workload used before python-ebpf became the default.
func PinPythonEnterpriseWorkloads(ctx context.Context, c client.Client, logger logr.Logger, odigosNs, odigosVersion string) {
	key := k8sconsts.OdigosDeploymentConfigMapPythonEbpfDefaultMigrationKey

	completed, err := isCompleted(ctx, c, odigosNs, key)
	if err != nil {
		logger.Error(err, "unable to read migration status, skipping", "migration", key)
		return
	}
	if completed {
		return
	}

	record := Record{OdigosVersion: odigosVersion, Time: time.Now().UTC()}
	pinned, err := pinPythonEnterpriseWorkloads(ctx, c, odigosNs)
	if err != nil {
		logger.Error(err, "migration failed, it will run again on the next start", "migration", key)
		record.Error = err.Error()
	} else {
		logger.Info("migration completed", "migration", key, "pinnedWorkloads", pinned)
		record.Completed = true
	}

	if err := writeRecord(ctx, c, odigosNs, key, record); err != nil {
		logger.Error(err, "unable to record migration status", "migration", key)
	}
}

func pinPythonEnterpriseWorkloads(ctx context.Context, c client.Client, odigosNs string) (int, error) {
	var ics odigosv1.InstrumentationConfigList
	if err := c.List(ctx, &ics); err != nil {
		return 0, fmt.Errorf("listing instrumentation configs: %w", err)
	}

	var sources []k8sconsts.PodWorkload
	for i := range ics.Items {
		ic := &ics.Items[i]
		if !usesPythonEnterprise(ic) {
			continue
		}
		pw, err := workload.ExtractWorkloadInfoFromRuntimeObjectName(ic.Name, ic.Namespace)
		if err != nil {
			continue
		}
		sources = append(sources, pw)
	}

	if len(sources) == 0 {
		return 0, nil
	}

	slices.SortFunc(sources, func(a, b k8sconsts.PodWorkload) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})

	rule := &odigosv1.InstrumentationRule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      PythonEnterpriseRuleName,
			Namespace: odigosNs,
		},
		Spec: odigosv1.InstrumentationRuleSpec{
			RuleName:    "Keep python-enterprise for existing Python workloads",
			Notes:       pythonEnterpriseRuleNotes,
			Scopes:      &k8sconsts.SourcesScopes{Sources: sources},
			OtelDistros: &instrumentationrules.OtelDistros{OtelDistroNames: []string{pythonEnterpriseDistro}},
		},
	}
	err := c.Create(ctx, rule)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return 0, fmt.Errorf("creating instrumentation rule %s: %w", PythonEnterpriseRuleName, err)
	}
	return len(sources), nil
}

func usesPythonEnterprise(ic *odigosv1.InstrumentationConfig) bool {
	for _, container := range ic.Spec.Containers {
		if slices.Contains(pythonEnterpriseDistros, container.OtelDistroName) {
			return true
		}
	}
	return false
}
