package interrogation

import (
	"strconv"
	"strings"

	commoninterrogation "github.com/odigos-io/odigos/common/interrogation"
	"github.com/odigos-io/odigos/frontend/graph/model"
	"github.com/odigos-io/odigos/frontend/services/insights"
)

// Only JVM frames carry Java package names the classifier understands.
const (
	frameTypeJVM     = "jvm"
	frameTypeHotspot = "hotspot"
)

// Libraries classify as application code. Odigos agent frames are dropped at
// ingest, and are shown as runtime if any remain.
var frameKindToModel = map[commoninterrogation.FrameKind]model.InterrogationFrameKind{
	commoninterrogation.FrameKindApp:             model.InterrogationFrameKindApp,
	commoninterrogation.FrameKindRuntime:         model.InterrogationFrameKindRuntime,
	commoninterrogation.FrameKindInstrumentation: model.InterrogationFrameKindRuntime,
}

// classifyFrame returns the frame's kind. Non-JVM frames are treated as application
// code, as they were before classification.
func classifyFrame(name, frameType string) model.InterrogationFrameKind {
	if frameType != frameTypeJVM && frameType != frameTypeHotspot {
		return model.InterrogationFrameKindApp
	}
	return frameKindToModel[commoninterrogation.ClassifyFrame(name)]
}

// TransactionIDs parses GraphQL transaction ids for the insights API. Ids that
// aren't insights ids (signed 64-bit integers) match nothing, so they are
// dropped; ok is false when none is left.
func TransactionIDs(ids []string) (parsed []int64, ok bool) {
	for _, id := range ids {
		if n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err == nil {
			parsed = append(parsed, n)
		}
	}
	return parsed, len(parsed) > 0
}

// TransactionsToModel converts insights' call tree transactions to GraphQL
// models, keeping their order.
func TransactionsToModel(txs []insights.InterrogationCallTreeTransaction) []*model.InterrogationTransaction {
	out := make([]*model.InterrogationTransaction, 0, len(txs))
	for _, tx := range txs {
		out = append(out, &model.InterrogationTransaction{
			ID:                 strconv.FormatInt(tx.TransactionID, 10),
			OperationName:      optionalString(tx.OperationName),
			IdentityDimensions: insights.TransactionIdentityValuesToModel(tx.IdentityDimensions),
			Kind:               optionalString(tx.EntryKind),
			CallTree:           callTreeToModel(tx.Nodes),
		})
	}
	return out
}

func callTreeToModel(nodes []insights.InterrogationCallTreeNode) []*model.InterrogationCallTreeNode {
	out := make([]*model.InterrogationCallTreeNode, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, &model.InterrogationCallTreeNode{
			ID:         n.ID,
			ParentID:   optionalString(n.ParentID),
			Name:       n.FunctionName,
			FrameType:  n.FrameType,
			FrameKind:  classifyFrame(n.FunctionName, n.FrameType),
			SampleType: n.SampleType,
		})
	}
	return out
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// SourcesToModel converts insights' workloads with call trees to GraphQL models.
// Insights counts transactions per workload, so ContainerName is empty. Rows
// whose kind is not a known K8sResourceKind are dropped, since the enum could
// not be serialized.
func SourcesToModel(sources []insights.InterrogationPickerSource) []*model.InterrogationSource {
	out := make([]*model.InterrogationSource, 0, len(sources))
	for _, s := range sources {
		kind := model.K8sResourceKind(s.Kind)
		if !kind.IsValid() {
			continue
		}
		out = append(out, &model.InterrogationSource{
			ID:               &model.K8sWorkloadID{Namespace: s.Namespace, Kind: kind, Name: s.Name},
			TransactionCount: s.Transactions,
		})
	}
	return out
}
