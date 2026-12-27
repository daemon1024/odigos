package unixfd

const DefaultSocketPath = "/var/exchange/exchange.sock"

// Clients and servers of different releases talk to each other, so these can't change.
const (
	ReqGetTracesFD     = "GET_TRACES_FD"
	ReqGetLogsFD       = "GET_LOGS_FD"
	ReqGetProfilesAttr = "GET_PROF_ATTR"

	respOK = "OK"
)
