package migrations

import (
	"context"
	"encoding/json"
	"time"

	"github.com/odigos-io/odigos/api/k8sconsts"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Record is the JSON value stored under a migration key in the odigos-deployment ConfigMap.
type Record struct {
	// A failed migration is recorded with Completed false and runs again on the next start.
	Completed     bool      `json:"completed"`
	OdigosVersion string    `json:"odigosVersion"`
	Time          time.Time `json:"time"`
	Error         string    `json:"error,omitempty"`
}

func isCompleted(ctx context.Context, c client.Client, odigosNs, key string) (bool, error) {
	var cm corev1.ConfigMap
	if err := c.Get(ctx, types.NamespacedName{Namespace: odigosNs, Name: k8sconsts.OdigosDeploymentConfigMapName}, &cm); err != nil {
		return false, err
	}
	raw, ok := cm.Data[key]
	if !ok {
		return false, nil
	}
	var record Record
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return false, nil
	}
	return record.Completed, nil
}

func writeRecord(ctx context.Context, c client.Client, odigosNs, key string, record Record) error {
	value, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cm corev1.ConfigMap
		if err := c.Get(ctx, types.NamespacedName{Namespace: odigosNs, Name: k8sconsts.OdigosDeploymentConfigMapName}, &cm); err != nil {
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[key] = string(value)
		return c.Update(ctx, &cm)
	})
}
