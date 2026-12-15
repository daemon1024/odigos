package insights

import (
	"context"
	"net/http"
	"strconv"
)

// interrogationSourcesLimit is the most sources insights returns in one call.
const interrogationSourcesLimit = 1000

// InterrogationPickerSource is a workload that has call trees, with the number
// of transactions that have one. Only the fields the UI reads are decoded.
type InterrogationPickerSource struct {
	Namespace    string `json:"namespace"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Transactions int    `json:"transactions"`
}

// ListInterrogationSources returns the workloads that have call trees
// (GET /api/v1/interrogations/sources). Insights answers 503 not_enabled when
// interrogation is off.
func (c *Client) ListInterrogationSources(ctx context.Context) ([]InterrogationPickerSource, error) {
	endpoint := c.apiEndpoint("interrogations", "sources")
	query := endpoint.Query()
	query.Set("limit", strconv.Itoa(interrogationSourcesLimit))
	endpoint.RawQuery = query.Encode()
	return doList[InterrogationPickerSource](ctx, c, http.MethodGet, endpoint, nil)
}
