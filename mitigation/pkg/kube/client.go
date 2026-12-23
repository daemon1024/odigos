// Package kube is the agent's view of the cluster: it watches Mitigations
// and writes BinaryProfiles, through a REST client for
// mitigation.odigos.io/v1alpha1. No generated clientset: the API's own Go
// types are the scheme.
package kube

import (
	"context"
	"fmt"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/odigos-io/lego-ebpf/pkg/apis/mitigation/v1alpha1"
)

// Client talks to the mitigation.odigos.io/v1alpha1 API.
type Client struct {
	rest rest.Interface
}

// Config loads the client configuration from a kubeconfig file, or the
// in-cluster one when kubeconfig is empty.
func Config(kubeconfig string) (*rest.Config, error) {
	if kubeconfig == "" {
		return rest.InClusterConfig()
	}
	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}

// NewClient returns a client for the API group.
func NewClient(cfg *rest.Config, userAgent string) (*Client, error) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	c := rest.CopyConfig(cfg)
	c.GroupVersion = &v1alpha1.SchemeGroupVersion
	c.APIPath = "/apis"
	c.NegotiatedSerializer = serializer.NewCodecFactory(scheme).WithoutConversion()
	c.UserAgent = userAgent
	rc, err := rest.RESTClientFor(c)
	if err != nil {
		return nil, err
	}
	return &Client{rest: rc}, nil
}

// WatchMitigations calls onChange with every Mitigation, sorted by name,
// once the first list is in and after every change, until ctx is done.
// Bursts of changes are delivered as one call.
func (c *Client) WatchMitigations(ctx context.Context, onChange func([]v1alpha1.Mitigation)) error {
	lw := cache.NewListWatchFromClient(c.rest, "mitigations", metav1.NamespaceAll, fields.Everything())
	inf := cache.NewSharedIndexInformer(lw, &v1alpha1.Mitigation{}, 0, cache.Indexers{})
	changed := make(chan struct{}, 1)
	poke := func(any) {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    poke,
		UpdateFunc: func(_, o any) { poke(o) },
		DeleteFunc: poke,
	}); err != nil {
		return err
	}
	go inf.Run(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), inf.HasSynced) {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("list Mitigations: the watch never synced")
	}
	poke(nil)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			// Let a burst settle, so a list of fifty Mitigations is one call.
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return nil
			}
			var ms []v1alpha1.Mitigation
			for _, o := range inf.GetStore().List() {
				if m, ok := o.(*v1alpha1.Mitigation); ok {
					ms = append(ms, *m.DeepCopy())
				}
			}
			sort.Slice(ms, func(i, j int) bool { return ms[i].Name < ms[j].Name })
			onChange(ms)
		}
	}
}
