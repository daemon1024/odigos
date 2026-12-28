package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// leaseServer is an API server that knows one Lease and refuses everything the
// controller's Role does not allow.
type leaseServer struct {
	mu       sync.Mutex
	lease    *coordinationv1.Lease
	renewals int
	refused  []string
}

func (s *leaseServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const leases = "/apis/coordination.k8s.io/v1/namespaces/odigos-system/leases"
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	write := func(code int) {
		var l coordinationv1.Lease
		if err := json.NewDecoder(r.Body).Decode(&l); err != nil {
			reply(http.StatusBadRequest, metav1.Status{Status: "Failure", Code: http.StatusBadRequest, Message: err.Error()})
			return
		}
		l.APIVersion, l.Kind = "coordination.k8s.io/v1", "Lease"
		s.lease = &l
		reply(code, &l)
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == leases:
		write(http.StatusCreated)
	case r.Method == http.MethodGet && r.URL.Path == leases+"/"+LeaderElectionID && s.lease != nil:
		reply(http.StatusOK, s.lease)
	case r.Method == http.MethodPut && r.URL.Path == leases+"/"+LeaderElectionID:
		s.renewals++
		write(http.StatusOK)
	case r.Method == http.MethodGet && r.URL.Path == leases+"/"+LeaderElectionID:
		reply(http.StatusNotFound, metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/namespaces/odigos-system/events"):
		reply(http.StatusCreated, map[string]string{"kind": "Event", "apiVersion": "v1"})
	default:
		s.refused = append(s.refused, r.Method+" "+r.URL.Path)
		reply(http.StatusForbidden, metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden})
	}
}

func (s *leaseServer) holder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lease == nil || s.lease.Spec.HolderIdentity == nil {
		return ""
	}
	return *s.lease.Spec.HolderIdentity
}

func (s *leaseServer) renewed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.renewals > 0
}

func TestLeadsAndServesHealth(t *testing.T) {
	api := &leaseServer{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	cfg := &rest.Config{Host: srv.URL}
	cfg.ContentType = "application/json"
	mgr, err := New(cfg, Options{Namespace: "odigos-system", HealthProbeBindAddress: addr})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()

	select {
	case <-mgr.Elected():
	case err := <-done:
		t.Fatalf("stopped: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("not elected within 10s")
	}
	if api.holder() == "" {
		t.Error("elected without holding the Lease")
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		resp, err := http.Get(fmt.Sprintf("http://%s%s", addr, path))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %s", path, resp.Status)
		}
	}

	// The leader renews as soon as it is elected. This server, unlike a real
	// one, takes a stale write: a renewal cut off by cancel could arrive after
	// the release and undo it.
	for deadline := time.Now().Add(10 * time.Second); !api.renewed(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the Lease was not renewed within 10s")
		}
	}

	// It lets the Lease go when it stops, so the next one leads at once.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop within 10s")
	}
	if h := api.holder(); h != "" {
		t.Errorf("the Lease is still held by %s", h)
	}
	if len(api.refused) > 0 {
		t.Errorf("asked for more than its Role allows: %q", api.refused)
	}
}

// The Role names the Lease the code uses.
func TestRoleNamesTheLease(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "controller", "controller.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("resourceNames: [%q]", LeaderElectionID); !strings.Contains(string(raw), want) {
		t.Errorf("config/controller/controller.yaml has no %s", want)
	}
}
