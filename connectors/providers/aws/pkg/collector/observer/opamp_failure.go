package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"

	"github.com/odigos-io/odigos/connectors/base/domain/collectorreport"
	"github.com/odigos-io/odigos/connectors/base/domain/collectorstatus"
	"github.com/odigos-io/odigos/connectors/spec"
)

// LogsReader is the slice of CloudWatch Logs the observer reads: the Collector's own log group.
type LogsReader interface {
	FilterLogEvents(ctx context.Context, in *cloudwatchlogs.FilterLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

// OpAMPFailure is the most recent reason the Collector logged for failing to connect over OpAMP. It is
// the one error the Collector cannot report to Odigos itself: the session it would report it on is the
// one that failed.
type OpAMPFailure struct {
	Error string
	At    time.Time
}

const (
	// opampFailureLookback keeps the answer about the tasks running now: a replaced task's stream
	// stops growing when it stops.
	opampFailureLookback = 10 * time.Minute
	// opampFailurePages bounds the read; the Supervisor retries with backoff, so a few pages hold the
	// latest attempt.
	opampFailurePages = 5
	// opampFailureLine is what the Supervisor logs when its OpAMP client cannot connect.
	opampFailureLine = "Failed to connect to the OpAMP server"
)

// lastOpAMPFailure reads the latest OpAMP connection failure from the Collector's log group.
//
// Best effort: a connector without logs:FilterLogEvents, or a log group it cannot read, gets no
// explanation and the rest of the diagnosis stands.
func (o *Observer) lastOpAMPFailure(ctx context.Context, region, logGroup string) OpAMPFailure {
	api, err := o.Clients.Logs(ctx, region)
	if err != nil {
		log.Debug("cannot read the Collector's logs", "region", region, "error", err)
		return OpAMPFailure{}
	}
	in := &cloudwatchlogs.FilterLogEventsInput{
		LogGroupName:  aws.String(logGroup),
		FilterPattern: aws.String(`"` + opampFailureLine + `"`),
		StartTime:     aws.Int64(o.now().Add(-opampFailureLookback).UnixMilli()),
	}
	var latest OpAMPFailure
	for range opampFailurePages {
		out, err := api.FilterLogEvents(ctx, in)
		if err != nil {
			log.Debug("cannot read the Collector's logs", "region", region, "logGroup", logGroup, "error", err)
			return latest
		}
		for _, event := range out.Events {
			at := time.UnixMilli(aws.ToInt64(event.Timestamp)).UTC()
			if at.After(latest.At) {
				latest = OpAMPFailure{Error: opampFailureError(aws.ToString(event.Message)), At: at}
			}
		}
		if out.NextToken == nil {
			break
		}
		in.NextToken = out.NextToken
	}
	return latest
}

// opampFailureError extracts the error from a Supervisor log line, which ends in a JSON field set:
// `... Failed to connect to the OpAMP server	{"error": "tls: failed to verify certificate: ..."}`.
func opampFailureError(line string) string {
	if i := strings.Index(line, "{"); i >= 0 {
		var fields struct {
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line[i:]), &fields) == nil && fields.Error != "" {
			return fields.Error
		}
	}
	if i := strings.Index(line, opampFailureLine); i >= 0 {
		return strings.TrimSpace(line[i:])
	}
	return strings.TrimSpace(line)
}

// opampConnectProblems turns the Collector's own connection error into the problem a reader acts on.
//
// Recorded under collectorstatus.OpAMPConnectFailedPrefix, so the report shows it as its own issue rather
// than leaving the load balancer's failing health checks, which follow from it, as the only explanation.
func opampConnectProblems(in DiagnosisInput) []collectorstatus.Problem {
	failure := in.OpAMPFailure
	if failure.Error == "" || in.Liveness == collectorreport.LivenessLive {
		return nil
	}
	severity := collectorstatus.SeverityError
	consequence := "Until it connects it has no configuration, so its load balancer health checks fail as well"
	if in.Liveness == collectorreport.LivenessStale {
		// It connected before and keeps exporting under its last configuration.
		severity = collectorstatus.SeverityDegraded
		consequence = "It keeps running on its last configuration, which Odigos cannot change until it reconnects"
	}
	remedy := explainOpAMPFailure(failure.Error)
	if in.Mode == spec.ModeManual && strings.Contains(remedy, "spec.collectorOpAMP") {
		remedy += ", then re-apply the published artifacts"
	}
	return []collectorstatus.Problem{{
		Code:     collectorstatus.CodeOpAMPConnectFailed,
		Severity: severity,
		Message: fmt.Sprintf("%s %s. The Collector on %s last reported %q at %s. %s",
			collectorstatus.OpAMPConnectFailedPrefix, remedy, in.Network.NetworkID, failure.Error,
			failure.At.Format(time.RFC3339), consequence),
	}}
}

// explainOpAMPFailure names the cause behind a Supervisor connection error, and what changes it.
func explainOpAMPFailure(err string) string {
	switch {
	case strings.Contains(err, "x509: certificate signed by unknown authority"):
		return "the OpAMP endpoint presents a certificate the Collector does not trust. Set " +
			"spec.collectorOpAMP.tls.caPEM on the OdigosCloudConnector to the CA that signed it, or for a " +
			"test environment spec.collectorOpAMP.tls.insecureSkipVerify"
	case strings.Contains(err, "x509: certificate is valid for"),
		strings.Contains(err, "doesn't contain any IP SANs"),
		strings.Contains(err, "x509: certificate is not valid for any names"):
		return "the OpAMP endpoint presents a certificate that is not issued for the host the Collector " +
			"dials. Use an endpoint whose host is on the certificate, or for a test environment set " +
			"spec.collectorOpAMP.tls.insecureSkipVerify"
	case strings.Contains(err, "x509: certificate has expired or is not yet valid"):
		return "the OpAMP endpoint presents a certificate that has expired or is not yet valid. Renew " +
			"Central's certificate"
	case strings.Contains(err, "first record does not look like a TLS handshake"):
		return "the OpAMP endpoint answered without TLS. If it is meant to be plaintext, use a ws:// " +
			"endpoint and set spec.collectorOpAMP.allowPlaintext; otherwise point it at Central's TLS listener"
	case strings.Contains(err, "x509:"), strings.Contains(err, "tls:"):
		return "the TLS handshake with the OpAMP endpoint failed"
	case strings.Contains(err, "bad handshake"):
		return "the OpAMP endpoint was reached but refused the connection, which is the Collector's " +
			"credential or Central's routing to this connector rather than the network"
	case strings.Contains(err, "no such host"):
		return "the Collector cannot resolve the OpAMP endpoint's host name"
	case strings.Contains(err, "connection reset"):
		return "the connection to the OpAMP endpoint was reset, by the endpoint or by something on the way " +
			"to it such as a proxy or firewall"
	case strings.Contains(err, "i/o timeout"), strings.Contains(err, "connection refused"),
		strings.Contains(err, "network is unreachable"):
		return "the Collector cannot reach the OpAMP endpoint; its subnets need egress to Central"
	default:
		return "the connection failed"
	}
}
