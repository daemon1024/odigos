package schema

// RequestTxn is a transaction's identity as the model reads it.
type RequestTxn struct {
	ID           string `json:"id"`
	RootSpanName string `json:"rootSpanName"`
	RootSpanKind string `json:"rootSpanKind"`
}

// RequestCallEdge is a merged caller→callee link between application functions.
type RequestCallEdge struct {
	Caller string `json:"caller"`
	Callee string `json:"callee"`
}
