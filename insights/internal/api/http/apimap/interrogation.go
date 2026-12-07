package apimap

import (
	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/repo"
)

// callTreeRootParent is the parent stored for a call tree's roots.
const callTreeRootParent = "root"

// InterrogationCallTreeList maps call tree transactions to the wire type.
func InterrogationCallTreeList(in []repo.CallTreeTransaction) apitypes.InterrogationCallTreeList {
	items := make([]apitypes.InterrogationCallTreeTransaction, len(in))
	for i, tx := range in {
		nodes := make([]apitypes.InterrogationCallTreeNode, len(tx.Nodes))
		for j, n := range tx.Nodes {
			nodes[j] = FromCallTreeNode(n)
		}
		// Both stay empty, so absent on the wire, until the transaction is stored.
		name, dims := wireOperationIdentity(tx.Operation)
		items[i] = apitypes.InterrogationCallTreeTransaction{
			TransactionId:      tx.TransactionID,
			Operation:          tx.Operation,
			OperationName:      name,
			IdentityDimensions: dims,
			EntryKind:          tx.EntryKind,
			Nodes:              nodes,
		}
	}
	return apitypes.InterrogationCallTreeList{Count: len(items), Items: items}
}

// FromCallTreeNode maps one call tree node to the wire type. A transaction has
// a tree per sample type, and a call path has the same stored node id in each,
// so the wire id carries the sample type to stay unique within the transaction.
func FromCallTreeNode(n repo.CallTreeNode) apitypes.InterrogationCallTreeNode {
	out := apitypes.InterrogationCallTreeNode{
		Id:           callTreeNodeID(n.SampleType, n.NodeID),
		FunctionName: n.FunctionName,
		FrameType:    n.FrameType,
		SampleType:   n.SampleType,
	}
	if n.Parent != callTreeRootParent {
		out.ParentId = callTreeNodeID(n.SampleType, n.Parent)
	}
	return out
}

func callTreeNodeID(sampleType, nodeID string) string {
	return sampleType + ":" + nodeID
}
