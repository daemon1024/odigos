package consts

// Logical databases in odigos-cache (Redis), one per feature, so features never share a keyspace.
const (
	// RedisDBURLTemplatizationLiveTrafficLearning holds unmatched URL path counts
	// written by the url templatization exporter and learned from by the instrumentor.
	RedisDBURLTemplatizationLiveTrafficLearning = 0

	// RedisDBInterrogationProfilesTransactionsCorrelation holds profile stacks per trace,
	// written by the interrogation profiles exporter for correlating transactions with profiles.
	RedisDBInterrogationProfilesTransactionsCorrelation = 1
)

// RedisInterrogationProfileKeyPrefix prefixes the per-trace profile stacks hash in
// RedisDBInterrogationProfilesTransactionsCorrelation: the interrogation profiles
// exporter writes <prefix><hex(traceId)>, and insights reads it.
const RedisInterrogationProfileKeyPrefix = "odigos:interrogation:profile:"
