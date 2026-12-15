package insights

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListInterrogationSources(t *testing.T) {
	client, captured := newCapturingClient(t, `{"count":1,"items":[{"namespace":"claims-demo","kind":"Deployment","name":"claims-intake",
		"language":"java","transactions":6,"busy":true,"probes":2,"max_probes":20}]}`)

	got, err := client.ListInterrogationSources(context.Background())
	require.NoError(t, err)

	assert.Equal(t, http.MethodGet, captured.method)
	assert.Equal(t, "/api/v1/interrogations/sources", captured.path)
	assert.Equal(t, url.Values{"limit": {"1000"}}, captured.query)
	assert.Equal(t, []InterrogationPickerSource{{Namespace: "claims-demo", Kind: "Deployment", Name: "claims-intake", Transactions: 6}}, got)
}
