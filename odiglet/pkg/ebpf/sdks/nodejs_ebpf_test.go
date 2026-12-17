package sdks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/api/agentsignalconfig"
	"github.com/odigos-io/odigos/common/api/instrumentationrules"
	"github.com/odigos-io/odigos/instrumentation"

	nodejsebpf "github.com/odigos-io/experimental-instrumentations/nodejs-ebpf"
)

func TestNodejsEbpfStatus(t *testing.T) {
	failure := errors.New("select functions failed")
	got := nodejsEbpfStatus(map[string]error{
		"http":    nil,
		"express": nodejsebpf.ErrNoFunctionsMatched,
		"pg":      fmt.Errorf("pg: %w", nodejsebpf.ErrNoFunctionsMatched),
		"redis":   failure,
	})
	if want := map[string]error{"http": nil, "redis": failure}; !maps.Equal(got.Components, want) {
		t.Errorf("components = %v, want %v", got.Components, want)
	}

	pending := nodejsEbpfStatus(map[string]error{"http": nodejsebpf.ErrNoFunctionsMatched})
	if len(pending.Components) != 0 {
		t.Errorf("no libraries matched, got components %v", pending.Components)
	}
}

func TestNodejsEbpfConfigMapping(t *testing.T) {
	yes, maxLen := true, int64(512)
	got, err := nodejsEbpfConfig(&odigosv1.ContainerAgentConfig{
		Traces: &agentsignalconfig.AgentTracesConfig{
			TraceVerbosity: &instrumentationrules.TraceVerbosity{
				EnabledLibraries: []instrumentationrules.InstrumentationLibrary{{LibraryName: "express"}},
			},
			HeadersCollection: &instrumentationrules.HttpHeadersCollection{HeaderKeys: []string{"X-Tenant"}},
			PayloadCollection: &instrumentationrules.PayloadCollection{
				HttpResponse: &instrumentationrules.HttpPayloadCollection{MaxPayloadLength: &maxLen},
				Messaging:    &instrumentationrules.MessagingPayloadCollection{DropPartialPayloads: &yes},
			},
			CodeAttributes: &instrumentationrules.CodeAttributes{FilePath: &yes},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := nodejsebpf.Config{
		EnabledLibraries: []string{"express"},
		HTTPHeaders:      &nodejsebpf.HTTPHeadersConfig{RequestKeys: []string{"X-Tenant"}, ResponseKeys: []string{"X-Tenant"}},
		HTTPPayload:      &nodejsebpf.PayloadConfig{MaxPayloadLength: 512},
		MessagingPayload: &nodejsebpf.PayloadConfig{DropPartialPayloads: true},
		CodeAttributes:   &nodejsebpf.CodeAttributesConfig{FilePath: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("config =\n%#v\nwant\n%#v", got, want)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("nodejs-ebpf refuses the config: %v", err)
	}
}

func TestNodejsEbpfDefersToOtherAgents(t *testing.T) {
	v1 := &recordingFactory{}
	f := NewNodejsEbpfInstrumentationFactory(nil, nil, false, nil, v1).(*NodejsEbpfInstrumentationFactory)
	f.procDir = fakeProcess(t, "ODIGOS_DISTRO_NAME=nodejs-enterprise\x00", "")
	if _, err := f.CreateInstrumentation(context.Background(), 4242, instrumentation.Settings{}); err == nil || err.Error() != "recorded" {
		t.Errorf("want the v1 factory, got %v", err)
	}
	f.procDir = fakeProcess(t, "ODIGOS_DISTRO_NAME=nodejs-community\x00", "")
	if _, err := f.CreateInstrumentation(context.Background(), 4242, instrumentation.Settings{}); err == nil || err.Error() == "recorded" {
		t.Errorf("another Node.js agent must be refused, got %v", err)
	}
}
