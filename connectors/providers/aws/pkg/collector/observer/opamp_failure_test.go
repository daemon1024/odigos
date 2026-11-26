package observer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cwltypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/odigos-io/odigos/connectors/base/domain/collectorreport"
	"github.com/odigos-io/odigos/connectors/base/domain/collectorstatus"
	basestore "github.com/odigos-io/odigos/connectors/base/store"
	"github.com/odigos-io/odigos/connectors/spec"
)

// untrustedLine is the line the Supervisor logs against a self-signed Central, as CloudWatch stores it.
const untrustedLine = "2026-11-25T14:20:28.063Z\terror\tsupervisor\tsupervisor/supervisor.go:707\tFailed to connect to the OpAMP server\t" +
	`{"error": "tls: failed to verify certificate: x509: certificate signed by unknown authority"}`

const untrustedError = "tls: failed to verify certificate: x509: certificate signed by unknown authority"

func TestOpAMPFailureErrorIsReadFromTheSupervisorLine(t *testing.T) {
	if got := opampFailureError(untrustedLine); got != untrustedError {
		t.Errorf("opampFailureError = %q, want %q", got, untrustedError)
	}
	if got := opampFailureError("error\tFailed to connect to the OpAMP server"); got != "Failed to connect to the OpAMP server" {
		t.Errorf("a line without its JSON fields lost the message: %q", got)
	}
}

func neverConnectedWith(err string, mutate func(*DiagnosisInput)) DiagnosisInput {
	return healthy(func(in *DiagnosisInput) {
		in.Liveness = collectorreport.LivenessNeverConnected
		in.Record.OpAMPLastSeenAt = nil
		in.OpAMPFailure = OpAMPFailure{Error: err, At: time.Date(2026, 11, 25, 14, 20, 28, 0, time.UTC)}
		if mutate != nil {
			mutate(in)
		}
	})
}

// TestAnUntrustedCertificateIsTheRecordedCause is the issue's case: the load balancer's failing health
// checks follow from the Collector never getting its configuration, and must not be the explanation.
func TestAnUntrustedCertificateIsTheRecordedCause(t *testing.T) {
	got := Diagnose(neverConnectedWith(untrustedError, func(in *DiagnosisInput) {
		in.Observation.TargetGroups[0].Targets = []Target{{State: targetUnhealthy, Reason: reasonFailedHealthChecks}}
		in.Observation.TargetGroups[1].Targets = []Target{{State: targetUnhealthy, Reason: reasonFailedHealthChecks}}
	}))

	problem := problemWith(t, got.Problems, collectorstatus.CodeOpAMPConnectFailed)
	if problem.Severity != collectorstatus.SeverityError {
		t.Errorf("severity = %s, want Error for a Collector that never connected", problem.Severity)
	}
	for _, want := range []string{"spec.collectorOpAMP.tls.caPEM", "insecureSkipVerify", untrustedError, testVPC} {
		if !strings.Contains(problem.Message, want) {
			t.Errorf("message does not name %q: %q", want, problem.Message)
		}
	}
	if got.Problems[0].Code != collectorstatus.CodeOpAMPConnectFailed {
		t.Errorf("first problem = %s, want the OpAMP failure ahead of the health checks it causes", got.Problems[0].Code)
	}
	if !strings.HasPrefix(got.Message, collectorstatus.OpAMPConnectFailedPrefix) {
		t.Errorf("recorded message does not lead with the OpAMP failure: %q", got.Message)
	}
	if hasProblem(got.Problems, ProblemNeverConnected) {
		t.Error("the generic never-connected guess was reported beside the known cause")
	}
}

func TestAStaleCollectorsFailureIsDegraded(t *testing.T) {
	got := Diagnose(neverConnectedWith(untrustedError, func(in *DiagnosisInput) {
		in.Liveness = collectorreport.LivenessStale
	}))
	if problem := problemWith(t, got.Problems, collectorstatus.CodeOpAMPConnectFailed); problem.Severity != collectorstatus.SeverityDegraded {
		t.Errorf("severity = %s, want Degraded for a Collector still running its last configuration", problem.Severity)
	}
}

func TestManualModeRemedyIncludesReapplying(t *testing.T) {
	got := Diagnose(neverConnectedWith(untrustedError, func(in *DiagnosisInput) { in.Mode = spec.ModeManual }))
	if problem := problemWith(t, got.Problems, collectorstatus.CodeOpAMPConnectFailed); !strings.Contains(problem.Message, "re-apply the published artifacts") {
		t.Errorf("a manual Collector's remedy does not say to re-apply: %q", problem.Message)
	}
}

func TestALiveCollectorReportsNoOldFailure(t *testing.T) {
	got := Diagnose(healthy(func(in *DiagnosisInput) {
		in.OpAMPFailure = OpAMPFailure{Error: untrustedError, At: time.Now()}
	}))
	if hasProblem(got.Problems, collectorstatus.CodeOpAMPConnectFailed) {
		t.Error("a live Collector reported a connection failure")
	}
}

func TestEachConnectionErrorNamesItsCause(t *testing.T) {
	for err, want := range map[string]string{
		untrustedError: "does not trust",
		"tls: failed to verify certificate: x509: certificate is valid for central.example.com, not 10.0.0.5":                      "not issued for the host",
		"tls: failed to verify certificate: x509: cannot validate certificate for 10.0.0.5 because it doesn't contain any IP SANs": "not issued for the host",
		"tls: failed to verify certificate: x509: certificate has expired or is not yet valid":                                     "expired",
		"tls: first record does not look like a TLS handshake":                                                                     "allowPlaintext",
		"websocket: bad handshake": "credential",
		"dial tcp: lookup central.example.com on 10.0.0.2:53: no such host":              "resolve",
		"dial tcp 10.0.0.5:443: i/o timeout":                                             "egress",
		"dial tcp 10.0.0.5:443: connect: connection refused":                             "egress",
		"read tcp 10.70.0.216:37446->104.154.89.105:443: read: connection reset by peer": "was reset",
	} {
		if got := explainOpAMPFailure(err); !strings.Contains(got, want) {
			t.Errorf("explainOpAMPFailure(%q) = %q, want it to mention %q", err, got, want)
		}
	}
}

// TestTheObserverReadsTheLogsOnlyWhenTheCollectorIsNotLive: a live Collector costs no log reads, and a
// Collector that never connected gets its own error recorded on its row.
func TestTheObserverReadsTheLogsOnlyWhenTheCollectorIsNotLive(t *testing.T) {
	for name, tc := range map[string]struct {
		lastSeen  *time.Time
		wantReads bool
	}{
		"never connected": {nil, true},
		"live":            {ago(5 * time.Second), false},
	} {
		t.Run(name, func(t *testing.T) {
			clients := newFakeClients()
			clients.ecs.withService(func(svc *ecstypes.Service) { svc.Tags = ecsTags(ourTags()) })
			clients.ecs.withRevision(revisionARN(1), func(td *ecstypes.TaskDefinition) {
				td.ContainerDefinitions[0].LogConfiguration = &ecstypes.LogConfiguration{
					LogDriver: ecstypes.LogDriverAwslogs,
					Options:   map[string]string{"awslogs-group": "/odigos/collector/" + testConnector},
				}
			})
			clients.elb.withHealthyIngress()
			clients.logs.events = []cwltypes.FilteredLogEvent{{
				Message:   aws.String(untrustedLine),
				Timestamp: aws.Int64(time.Now().Add(-time.Minute).UnixMilli()),
			}}
			store := newFakeStore().withRecord(func(rec *basestore.CollectorRecord) { rec.OpAMPLastSeenAt = tc.lastSeen })

			if err := testObserver(clients, store, spec.ModeAutomatic).
				ObserveCollector(context.Background(), testNetwork()); err != nil {
				t.Fatalf("ObserveCollector: %v", err)
			}
			if read := clients.logs.reads > 0; read != tc.wantReads {
				t.Fatalf("read the Collector's logs = %v, want %v", read, tc.wantReads)
			}
			if tc.wantReads && !strings.HasPrefix(store.message, collectorstatus.OpAMPConnectFailedPrefix) {
				t.Errorf("recorded message = %q, want the Collector's own OpAMP error", store.message)
			}
		})
	}
}
