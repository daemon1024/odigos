package snapshot

import (
	"context"
	"errors"
	"testing"

	"github.com/odigos-io/odigos/central-proxy/internal/logger"
	websocketserver "github.com/odigos-io/odigos/central-proxy/internal/websocket"
	"github.com/odigos-io/odigos/central-proxy/kube"
	odigosfake "github.com/odigos-io/odigos/api/generated/odigos/clientset/versioned/fake"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
)

// recordingSender fails the first len(errs) sends, then succeeds.
type recordingSender struct {
	sent int
	errs []error
}

func (s *recordingSender) SendSnapshot(*websocketserver.WebSocketMessageToCentralized) error {
	s.sent++
	if len(s.errs) == 0 {
		return nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return err
}

func newTestRunner(t *testing.T, sender MessageSender) *Runner {
	t.Helper()
	logger.InitLogger()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	client := &kube.Client{
		Interface:    kubernetesfake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}),
		OdigosClient: odigosfake.NewSimpleClientset(),
	}

	runner := NewRunner(ctx, "cluster-id", "cluster-name", client, sender, nil)
	if err := runner.cache.Start(ctx); err != nil {
		t.Fatalf("failed to start cache: %v", err)
	}
	if !runner.cache.HasChanges() {
		t.Fatal("cache is not dirty after the initial sync, so the test cannot send a snapshot")
	}

	return runner
}

func TestSendSnapshotIfChangedKeepsTheCacheDirtyWhenTheSendFails(t *testing.T) {
	sender := &recordingSender{errs: []error{errors.New("websocket write failed")}}
	runner := newTestRunner(t, sender)

	runner.sendSnapshotIfChanged()

	if sender.sent != 1 {
		t.Fatalf("snapshot sends = %d, want 1", sender.sent)
	}
	if !runner.cache.HasChanges() {
		t.Error("cache is clean after a failed send, so the dropped snapshot will never be retried")
	}
}

func TestSendSnapshotIfChangedRetriesASnapshotDroppedByAFailedSend(t *testing.T) {
	sender := &recordingSender{errs: []error{errors.New("websocket write failed")}}
	runner := newTestRunner(t, sender)

	// The first attempt fails while the connection is down; the second stands in
	// for the next tick of the runner's periodic safety net, after it recovered.
	runner.sendSnapshotIfChanged()
	runner.sendSnapshotIfChanged()

	if sender.sent != 2 {
		t.Fatalf("snapshot sends = %d, want 2: the cluster state lost by the failed send was never resent", sender.sent)
	}
	if runner.cache.HasChanges() {
		t.Error("cache is still dirty after the retry succeeded")
	}
}

func TestSendSnapshotIfChangedClearsTheCacheDirtyFlagOnSuccess(t *testing.T) {
	sender := &recordingSender{}
	runner := newTestRunner(t, sender)

	runner.sendSnapshotIfChanged()
	if sender.sent != 1 {
		t.Fatalf("snapshot sends = %d, want 1", sender.sent)
	}
	if runner.cache.HasChanges() {
		t.Fatal("cache is still dirty after a successful send")
	}

	// A clean cache must not produce a second snapshot.
	runner.sendSnapshotIfChanged()
	if sender.sent != 1 {
		t.Errorf("snapshot sends = %d, want 1: a clean cache resent a snapshot", sender.sent)
	}
}
