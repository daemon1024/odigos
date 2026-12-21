package ebpf

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/odigos-io/odigos/api/k8sconsts"
	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common/consts"
	"github.com/odigos-io/odigos/instrumentation/detector"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSettingsInstrumentationStartTime(t *testing.T) {
	t.Setenv(consts.CurrentNamespaceEnvVar, "odigos-system")
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := odigosv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	kd := &K8sProcessDetails{
		Pod:           &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "app-1", Namespace: "default"}},
		ContainerName: "app",
		Pw:            &k8sconsts.PodWorkload{Name: "app", Namespace: "default", Kind: k8sconsts.WorkloadKindDeployment},
		ProcEvent:     detector.ProcessEvent{ExecDetails: &detector.ExecDetails{}},
	}
	ic := &odigosv1.InstrumentationConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "deployment-app", Namespace: "default"},
		Spec:       odigosv1.InstrumentationConfigSpec{Containers: []odigosv1.ContainerAgentConfig{{ContainerName: "app"}}},
	}
	effectiveConfig := func(data string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: consts.OdigosEffectiveConfigName, Namespace: "odigos-system"},
			Data:       map[string]string{consts.OdigosConfigurationFileName: data},
		}
	}

	startTime := func(t *testing.T, cm *corev1.ConfigMap) (int64, bool) {
		t.Helper()
		ksg := &k8sSettingsGetter{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(ic, cm).Build()}
		settings, err := ksg.Settings(context.Background(), logr.Discard(), kd, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, attr := range settings.ResourceAttributes {
			if attr.Key == consts.OdigosInstrumentationStartTimeAttribute {
				return attr.Value.AsInt64(), true
			}
		}
		return 0, false
	}

	t.Run("enabled", func(t *testing.T) {
		before := time.Now().UnixNano()
		got, ok := startTime(t, effectiveConfig("addInstrumentationStartTime: true\n"))
		if !ok || got < before || got > time.Now().UnixNano() {
			t.Fatalf("got %d (present %v), want a value between %d and now", got, ok, before)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		if _, ok := startTime(t, effectiveConfig("")); ok {
			t.Fatal("start time attribute added while disabled")
		}
	})
}

func TestAppendContainerImageTag(t *testing.T) {
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "sidecar", Image: "envoyproxy/envoy:v1.30.0"},
		{Name: "app", Image: "registry.example.com:5000/shop/checkout:2.4.1"},
		{Name: "pinned", Image: "shop/pinned@sha256:959d1739054721c8d389a47ef6a07bb27f5d9d8871f8c3a9c516b1ebf28d1d99"},
	}}}

	got := appendContainerImageTag(nil, pod, "app")
	if len(got) != 1 || got[0] != semconv.ContainerImageTags("2.4.1") {
		t.Fatalf("app: got %v, want container.image.tag=2.4.1", got)
	}
	if got := appendContainerImageTag(nil, pod, "pinned"); len(got) != 0 {
		t.Fatalf("digest-only image should add no tag, got %v", got)
	}
	if got := appendContainerImageTag(nil, pod, "missing"); len(got) != 0 {
		t.Fatalf("unknown container should add no tag, got %v", got)
	}
}

func TestGetResourceAttributesProcessCommand(t *testing.T) {
	for _, tt := range []struct {
		name    string
		cmdline string
		want    string
	}{
		{name: "raw proc cmdline", cmdline: "java\x00-Dexample.option=redacted-fixture\x00-jar\x00app.jar\x00", want: "java"},
		{name: "raw argv0 with spaces", cmdline: "/opt/java runtime/bin/java\x00-jar\x00app.jar\x00", want: "/opt/java runtime/bin/java"},
		{name: "legacy space-separated cmdline", cmdline: "java -jar app.jar", want: "java"},
		{name: "command only", cmdline: "java", want: "java"},
		{name: "empty argv0", cmdline: "\x00-Dexample.option=redacted-fixture\x00"},
		{name: "empty cmdline"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kd := &K8sProcessDetails{
				Pod: &corev1.Pod{},
				Pw:  &k8sconsts.PodWorkload{},
				ProcEvent: detector.ProcessEvent{
					ExecDetails: &detector.ExecDetails{CmdLine: tt.cmdline},
				},
			}
			attrs, err := getResourceAttributes(kd)
			if err != nil {
				t.Fatal(err)
			}
			var commands []string
			for _, attr := range attrs {
				if attr.Key == semconv.ProcessCommandKey {
					commands = append(commands, attr.Value.AsString())
				}
			}
			if tt.want == "" {
				if len(commands) != 0 {
					t.Fatalf("expected no process.command attribute, got %q", commands)
				}
				return
			}
			if len(commands) != 1 || commands[0] != tt.want {
				t.Fatalf("process.command = %q, want [%q]", commands, tt.want)
			}
		})
	}
}
