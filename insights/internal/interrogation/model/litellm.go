// Package model holds what interrogations share about the in-cluster
// odigos-litellm endpoint: its address, the model alias, and the errors its
// responses map to. Provider routing is configured in LiteLLM, not here.
package model

const (
	// LiteLLMServiceURL is the cluster-local OpenAI-compatible endpoint.
	LiteLLMServiceURL = "http://odigos-litellm:4000/v1"
	// LiteLLMModelName is the fixed LiteLLM model_list alias (not the upstream model id).
	LiteLLMModelName = "interrogation"
)
