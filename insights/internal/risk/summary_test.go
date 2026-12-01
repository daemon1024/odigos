package risk

import (
	"testing"

	"github.com/odigos-io/odigos/insights/internal/repo"
)

func TestViolationTitleAndSummary(t *testing.T) {
	cases := []struct {
		key       repo.RuleKey
		offending string
		title     string
		summary   string
	}{
		{RuleAllowedCallers, "shop/frontend", "Caller not allowed", "New caller: shop/frontend."},
		{RuleAllowedCallees, "currency", "Call not allowed", "New call to: currency."},
		{RuleAllowedEgress, "postgres:5432", "Destination not allowed", "New external destination: postgres:5432."},
		{RuleAllowedTransactions, "HTTP\tGET /accounts/{id} [http.response.status_code=404]", "Transaction not allowed", "New transaction: HTTP GET /accounts/{id} returning 404."},
		{RuleAllowedTransactions, "GRPC\tshop.Cart/Get [rpc.grpc.status_code=5]", "Transaction not allowed", "New transaction: GRPC shop.Cart/Get returning gRPC status 5."},
		{RuleAllowedTransactions, "CONSUMER\taccount.events [tenant=a]", "Transaction not allowed", "New transaction: CONSUMER account.events with tenant=a."},
		{RuleAllowedTransactions, "GET /health", "Transaction not allowed", "New transaction: GET /health."},
		{RuleAttributeCorrelation, "user.id != account.owner", "Attribute correlation", "Attribute correlation broken by user.id != account.owner."},
		{"unknown_rule", "x", "unknown_rule", "unknown_rule broken by x."},
	}
	for _, c := range cases {
		if got := ViolationTitle(c.key); got != c.title {
			t.Errorf("ViolationTitle(%s) = %q, want %q", c.key, got, c.title)
		}
		if got := ViolationSummary(c.key, c.offending); got != c.summary {
			t.Errorf("ViolationSummary(%s, %q) = %q, want %q", c.key, c.offending, got, c.summary)
		}
	}
}
