package controllers

import (
	"context"
	"fmt"

	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/k8sutils/pkg/env"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// NewRuleCache builds the cache the API reads the runs' InstrumentationRules
// from on every replica: those in the Odigos namespace labeled with a run.
// The caller starts it. Reading any other type through it fails rather than
// starting a cluster-wide informer.
func NewRuleCache(ctx context.Context, cfg *rest.Config) (cache.Cache, error) {
	hasRun, err := labels.NewRequirement(k8sconsts.OdigosInterrogationIDLabel, selection.Exists, nil)
	if err != nil {
		return nil, err
	}
	c, err := cache.New(cfg, cache.Options{
		Scheme:                      scheme,
		DefaultTransform:            cache.TransformStripManagedFields(),
		ReaderFailOnMissingInformer: true,
		ByObject: map[client.Object]cache.ByObject{
			&odigosv1.InstrumentationRule{}: {
				Namespaces: map[string]cache.Config{env.GetCurrentNamespace(): {}},
				Label:      labels.NewSelector().Add(*hasRun),
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create interrogation rule cache: %w", err)
	}
	if _, err := c.GetInformer(ctx, &odigosv1.InstrumentationRule{}); err != nil {
		return nil, fmt.Errorf("InstrumentationRule informer: %w", err)
	}
	return c, nil
}

// NewDirectClient is a client that reads and writes the API server, for the
// API's enables and disables of the runs' rules.
func NewDirectClient(cfg *rest.Config) (client.Client, error) {
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("create interrogation rule client: %w", err)
	}
	return c, nil
}
