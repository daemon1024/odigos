package apimap

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/odigos-io/odigos/insights/internal/api/http/apitypes"
	"github.com/odigos-io/odigos/insights/internal/engine"
	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
	"github.com/odigos-io/odigos/insights/internal/repo"
	"github.com/odigos-io/odigos/insights/internal/risk"
)

// ServiceBehavior is what a service's own transaction baselines already hold,
// so a release that newly reaches the service is not charged with it.
type ServiceBehavior struct {
	Operations map[string]bool
	// Responses are the status codes the service returns per operation.
	Responses map[string][]string
	Edges     map[string]bool
	Peers     map[string]bool
	Libraries map[string]bool
	// Sites are the functions whose arguments the service's baselines hold.
	Sites map[string]bool
	// Queries are the database accesses the service's baselines hold, by queryName.
	Queries map[string]bool
}

type evidenceSpan struct {
	Svc string `json:"svc"`
	Op  string `json:"op"`
}

type evidenceEdge struct {
	From evidenceSpan `json:"from"`
	To   evidenceSpan `json:"to"`
}

type evidencePeer struct {
	Host  string `json:"host"`
	Port  int    `json:"port"`
	Owner string `json:"owner"`
}

type evidenceLibrary struct {
	NS string `json:"ns"`
}

type evidenceSite struct {
	Site string `json:"site"`
	Kind string `json:"kind"`
}

type evidenceQuery struct {
	Op    string `json:"op"`
	Table string `json:"table"`
}

func queryName(op, table string) string {
	return strings.TrimSpace(op + " " + table)
}

// evidenceNewSite is a function seen for the first time in the transaction, as
// opposed to a known function called with new arguments.
const evidenceNewSite = "new_site"

type anomalyEvidence struct {
	Edges struct {
		New []evidenceEdge `json:"new_edges"`
	}
	Egress struct {
		New []evidencePeer `json:"new_peers"`
	}
	Libraries struct {
		New []evidenceLibrary `json:"new_libs"`
	}
	Args struct {
		New []evidenceSite `json:"new_deviations"`
	}
	DB struct {
		New []evidenceQuery `json:"new_accesses"`
	}
	Latency struct {
		P99      int64 `json:"latency_p99"`
		Observed int64 `json:"latency_us"`
	}
	Payload struct {
		Request     int64 `json:"request_body_size"`
		RequestP99  int64 `json:"request_p99"`
		Response    int64 `json:"response_body_size"`
		ResponseP99 int64 `json:"response_p99"`
	}
}

// EdgeKey and PeerKey name an edge and a peer the same way in evidence and in
// baselines, so the two can be compared.
func EdgeKey(fromSvc, fromOp, toSvc, toOp string) string {
	return fromSvc + "\x00" + fromOp + "\x00" + toSvc + "\x00" + toOp
}

func PeerKey(host string, port int) string {
	if port == 0 {
		return host
	}
	return fmt.Sprintf("%s:%d", host, port)
}

func parseAnomalyEvidence(raw json.RawMessage) anomalyEvidence {
	var classes map[string]json.RawMessage
	var ev anomalyEvidence
	if json.Unmarshal(raw, &classes) != nil {
		return ev
	}
	_ = json.Unmarshal(classes[string(repo.D1CallEdges)], &ev.Edges)
	_ = json.Unmarshal(classes[string(repo.D2Egress)], &ev.Egress)
	_ = json.Unmarshal(classes[string(repo.D5Libraries)], &ev.Libraries)
	_ = json.Unmarshal(classes[string(repo.D4ArgsReturns)], &ev.Args)
	_ = json.Unmarshal(classes[string(repo.D6DBAccess)], &ev.DB)
	// An access with neither operation nor table names nothing to show.
	ev.DB.New = slices.DeleteFunc(ev.DB.New, func(q evidenceQuery) bool { return queryName(q.Op, q.Table) == "" })
	_ = json.Unmarshal(classes[string(repo.D3Latency)], &ev.Latency)
	_ = json.Unmarshal(classes[string(repo.D7PayloadSize)], &ev.Payload)
	return ev
}

type releaseChange struct {
	change apitypes.ReleaseChange
	// caller is the release's own operation that makes a call.
	caller string
	// Anomalies count the release's traces and violations count spans, which can
	// be several per trace and on another service, so the two are not added up.
	traces     int64
	spans      int64
	downstream map[string]bool
	libraries  map[string]bool
	guardrails map[string]bool
	details    map[string]bool
}

type releaseChanges struct {
	service      string
	known        func(service string) ServiceBehavior
	libraryCalls func(a repo.AnomalyIssue) map[string][]string
	byKey        map[string]*releaseChange
}

func (r *releaseChanges) get(kind apitypes.ReleaseChangeKind, key, title, targetService, targetOperation string) *releaseChange {
	k := string(kind) + "\x00" + key
	if c, ok := r.byKey[k]; ok {
		return c
	}
	c := &releaseChange{
		change: apitypes.ReleaseChange{
			Kind: kind, Title: title, TargetService: targetService, TargetOperation: targetOperation,
			Status: apitypes.ReleaseChangeStatusLearned,
		},
		downstream: map[string]bool{}, libraries: map[string]bool{}, guardrails: map[string]bool{}, details: map[string]bool{},
	}
	r.byKey[k] = c
	return c
}

func (r *releaseChanges) other() *releaseChange {
	return r.get(apitypes.Other, "", "Other changes", "", "")
}

// behavior is an existing transaction of the release that now behaves
// differently, with what changed as details.
func (r *releaseChanges) behavior(operation string) *releaseChange {
	return r.get(apitypes.ChangedBehavior, operation, operation, r.service, operation)
}

// fileAccess lists the release's operations that now open files.
func (r *releaseChanges) fileAccess() *releaseChange {
	return r.get(apitypes.FileAccess, "", "New file access", r.service, "")
}

func (c *releaseChange) count(traces, spans int64, score int, status apitypes.ReleaseChangeStatus) {
	c.traces += traces
	c.spans = max(c.spans, spans)
	c.change.Count = cmp.Or(c.traces, c.spans)
	c.change.Score = max(c.change.Score, score)
	if statusRank(status) > statusRank(c.change.Status) {
		c.change.Status = status
	}
}

func (c *releaseChange) addDownstream(item string, known bool, response string) {
	if _, seen := c.downstream[item]; seen {
		return
	}
	c.downstream[item] = known
	c.change.Downstream = append(c.change.Downstream, apitypes.ReleaseDownstreamItem{Item: item, Known: known, Response: response})
}

func (c *releaseChange) addFinding(key string) {
	if !slices.Contains(c.change.FindingKeys, key) {
		c.change.FindingKeys = append(c.change.FindingKeys, key)
	}
}

func (c *releaseChange) addDetail(detail string) {
	if !c.details[detail] {
		c.details[detail] = true
		c.change.Details = append(c.change.Details, detail)
	}
}

// An alerted change outranks a held one, which outranks a learned one.
func statusRank(s apitypes.ReleaseChangeStatus) int {
	switch s {
	case apitypes.ReleaseChangeStatusAlerted:
		return 3
	case apitypes.ReleaseChangeStatusHeld:
		return 2
	case apitypes.ReleaseChangeStatusAccepted:
		return 1
	default:
		return 0
	}
}

// A change that arrives after the release was accepted is held like the first
// ones; a rejected release holds nothing.
func findingStatus(held, learned bool, status string, rejected bool) apitypes.ReleaseChangeStatus {
	switch {
	case learned:
		return apitypes.ReleaseChangeStatusLearned
	case status == string(repo.AnomalyIssueAccepted):
		return apitypes.ReleaseChangeStatusAccepted
	case status != string(repo.AnomalyIssueOpen):
		return apitypes.ReleaseChangeStatusLearned
	case held && !rejected:
		return apitypes.ReleaseChangeStatusHeld
	default:
		return apitypes.ReleaseChangeStatusAlerted
	}
}

// libraryName drops the instrumentation module prefix, e.g.
// ".../ebpf-java-instrumentation/org/hibernate" -> "org/hibernate".
func libraryName(ns string) string {
	if i := strings.Index(ns, "-instrumentation/"); i >= 0 {
		return ns[i+len("-instrumentation/"):]
	}
	return ns[strings.LastIndex(ns, "/")+1:]
}

// LibraryCalls maps each library of the service's own spans to the other
// services its spans lead to, e.g. a Kafka producer to "kafka". An HTTP client
// that makes two calls leads to both. A span that leads to several, like the
// transaction's entry span, says nothing.
func LibraryCalls(spans []engine.SpanView, service string) map[string][]string {
	children := map[string][]engine.SpanView{}
	for _, s := range spans {
		children[s.ParentSpanID] = append(children[s.ParentSpanID], s)
	}
	calls := map[string][]string{}
	for _, s := range spans {
		if s.Service != service || s.Scope == "" {
			continue
		}
		reached := spanReaches(s, service, children)
		if len(reached) != 1 {
			continue
		}
		// SpanView.Scope is "name@version"; library evidence has the name only.
		library := s.Scope
		if i := strings.LastIndex(library, "@"); i > 0 {
			library = library[:i]
		}
		if !slices.Contains(calls[library], reached[0]) {
			calls[library] = append(calls[library], reached[0])
		}
	}
	return calls
}

// spanReaches lists the other services under a span: by their own spans, or by
// the host a client or producer span of the service sends to.
func spanReaches(span engine.SpanView, service string, children map[string][]engine.SpanView) []string {
	var reached []string
	add := func(svc string) {
		if svc != "" && svc != service && !slices.Contains(reached, svc) {
			reached = append(reached, svc)
		}
	}
	queue := []engine.SpanView{span}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if s.Service != service {
			add(s.Service)
			continue
		}
		if s.Kind == "CLIENT" || s.Kind == "PRODUCER" {
			attrs := s.AttrMap()
			add(hostService(cmp.Or(attrs[semconv.ServerAddress], attrs[semconv.LegacyNetPeerName])))
		}
		queue = append(queue, children[s.SpanID]...)
	}
	return reached
}

// BuildReleaseChanges groups the findings a release caused by what changed in
// its code: each service it now calls, endpoint it now serves or host it now
// reaches is one change, with what happened because of it inside. known
// returns what a called service's own baselines already hold. libraryCalls,
// when set, returns LibraryCalls for an anomaly's sample trace.
func BuildReleaseChanges(u repo.Upgrade, anomalies []repo.AnomalyIssue, violations []repo.GuardrailViolationGroup, known func(service string) ServiceBehavior, libraryCalls func(a repo.AnomalyIssue) map[string][]string) []apitypes.ReleaseChange {
	r := &releaseChanges{service: u.Service, known: known, libraryCalls: libraryCalls, byKey: map[string]*releaseChange{}}
	rejected := u.ReviewDecision == repo.UpgradeRejected
	evidence := make([]anomalyEvidence, len(anomalies))
	for i, a := range anomalies {
		evidence[i] = parseAnomalyEvidence(a.Evidence)
		for _, e := range evidence[i].Edges.New {
			if e.From.Svc == u.Service && e.To.Svc != u.Service {
				r.callTo(entryOperation(a.Operation), e.To.Svc, e.To.Op)
			}
		}
		for _, p := range evidence[i].Egress.New {
			if p.Owner == u.Service && r.inCluster(p.Host) {
				r.callTo(entryOperation(a.Operation), hostService(p.Host), "")
			}
		}
	}
	for i, a := range anomalies {
		r.addAnomaly(a, evidence[i], findingStatus(a.HeldForReview, a.Learned, string(a.Status), rejected))
	}
	for _, g := range violations {
		r.addViolation(g, findingStatus(g.HeldForReview, g.Learned, string(g.Status), rejected))
	}

	out := make([]apitypes.ReleaseChange, 0, len(r.byKey))
	for _, c := range r.byKey {
		c.change.Severity = severityFor(c.change.Score)
		out = append(out, c.change)
	}
	slices.SortFunc(out, func(a, b apitypes.ReleaseChange) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.Count, a.Count), strings.Compare(a.Title, b.Title))
	})
	return out
}

func (r *releaseChanges) addAnomaly(a repo.AnomalyIssue, ev anomalyEvidence, status apitypes.ReleaseChangeStatus) {
	touched := map[*releaseChange]bool{}
	callBySvc := map[string]*releaseChange{}
	// own is what the release's code does new in this trace (calls, then hosts):
	// its plumbing, libraries and latency belong to these changes.
	var own []*releaseChange
	caller := entryOperation(a.Operation)

	for _, e := range ev.Edges.New {
		if e.From.Svc != r.service || e.To.Svc == r.service {
			continue
		}
		c := r.callTo(caller, e.To.Svc, e.To.Op)
		if _, ok := callBySvc[e.To.Svc]; !ok {
			callBySvc[e.To.Svc] = c
			own = append(own, c)
		}
		touched[c] = true
		if e.To.Op != c.change.TargetOperation {
			callee := r.known(e.To.Svc)
			c.addDownstream(e.To.Svc+" "+e.To.Op, callee.Operations[e.To.Op], strings.Join(callee.Responses[e.To.Op], ", "))
		}
	}
	topic := r.unlinkedTopic(ev, callBySvc)
	for _, p := range ev.Egress.New {
		if p.Owner != r.service {
			continue
		}
		// A call whose trace was not linked to the called service shows only as
		// egress to the service's in-cluster name.
		if svc := hostService(p.Host); r.inCluster(p.Host) {
			c := r.callTo(caller, svc, topic)
			if _, seen := callBySvc[svc]; !seen {
				callBySvc[c.change.TargetService] = c
				own = append(own, c)
			}
			touched[c] = true
			continue
		}
		if _, implied := callBySvc[hostService(p.Host)]; implied {
			continue
		}
		peer := PeerKey(p.Host, p.Port)
		c := r.get(apitypes.Egress, peer, r.service+" → "+peer, peer, "")
		own = append(own, c)
		touched[c] = true
	}
	// Once a new call is learned, later traces deviate only on what the call
	// brought along, so they belong to the calls this operation makes.
	callRelated := slices.ContainsFunc(a.TriggeredClasses, func(class repo.DeviationClass) bool {
		return class == repo.D1CallEdges || class == repo.D2Egress || class == repo.D5Libraries
	})
	if len(own) == 0 && callRelated {
		own = r.callsFrom(caller)
		for _, c := range own {
			callBySvc[c.change.TargetService] = c
			touched[c] = true
		}
	}

	for _, e := range ev.Edges.New {
		switch {
		case e.From.Svc == r.service && e.To.Svc == r.service && strings.HasPrefix(e.To.Op, "syscall "):
			f := r.fileAccess()
			f.addDetail(e.From.Op)
			touched[f] = true
		case e.From.Svc == r.service && e.To.Svc == r.service:
			if len(own) == 0 {
				o := r.other()
				o.addDetail(e.From.Op + " → " + e.To.Op)
				touched[o] = true
			}
		case e.From.Svc != r.service:
			item := e.From.Op + " → " + e.To.Op
			if e.To.Svc != e.From.Svc {
				item = e.From.Op + " → " + e.To.Svc + " " + e.To.Op
			}
			if c, ok := callBySvc[e.From.Svc]; ok {
				c.addDownstream(item, r.known(e.From.Svc).Edges[EdgeKey(e.From.Svc, e.From.Op, e.To.Svc, e.To.Op)], "")
			} else {
				o := r.other()
				o.addDetail(e.From.Svc + " " + item)
				touched[o] = true
			}
		}
	}

	for _, p := range ev.Egress.New {
		if p.Owner == r.service {
			continue
		}
		peer := PeerKey(p.Host, p.Port)
		if c, ok := callBySvc[p.Owner]; ok {
			c.addDownstream("egress "+peer, r.known(p.Owner).Peers[peer], "")
			continue
		}
		o := r.other()
		o.addDetail(p.Owner + " egress " + peer)
		touched[o] = true
	}

	var libraryCalls map[string][]string
	for _, l := range ev.Libraries.New {
		name := libraryName(l.NS)
		placed := false
		for svc, c := range callBySvc {
			if r.known(svc).Libraries[l.NS] {
				c.addDownstream("library "+name, true, "")
				placed = true
				break
			}
		}
		if placed {
			continue
		}
		// The kernel library only says a syscall span was recorded; the
		// "→ syscall openat" edge names the operation that opened a file.
		if strings.Contains(l.NS, "/kernel") {
			continue
		}
		// Evidence does not say which call a library made; the sample trace's
		// spans do, also when the call is not new in this trace. A library no
		// span ties to a call stays with the release.
		var calls []*releaseChange
		if r.libraryCalls != nil && len(own) > 0 {
			if libraryCalls == nil {
				libraryCalls = r.libraryCalls(a)
			}
			for _, svc := range libraryCalls[l.NS] {
				if c, ok := callBySvc[svc]; ok {
					calls = append(calls, c)
				} else if c, ok := r.byKey[callKey(caller, svc)]; ok {
					calls = append(calls, c)
				}
			}
		}
		if len(calls) == 0 && len(own) == 1 {
			calls = own
		}
		for _, c := range calls {
			if !c.libraries[name] {
				c.libraries[name] = true
				c.change.Libraries = append(c.change.Libraries, name)
			}
		}
		if len(calls) > 0 {
			continue
		}
		o := r.other()
		o.addDetail("library " + name)
		touched[o] = true
	}

	if slices.Contains(a.TriggeredClasses, repo.D3Latency) && ev.Latency.Observed > 0 {
		latency := apitypes.ReleaseLatency{ObservedUs: ev.Latency.Observed, BaselineUs: ev.Latency.P99}
		targets := own
		if len(targets) == 0 {
			targets = []*releaseChange{r.behavior(caller)}
		}
		for _, c := range targets {
			if c.change.Latency == nil || latency.ObservedUs > c.change.Latency.ObservedUs {
				l := latency
				c.change.Latency = &l
			}
			touched[c] = true
		}
	}

	calleeArgs := r.addCalleeSites(ev.Args.New, callBySvc)
	calleeQueries := r.addCalleeQueries(ev.DB.New, callBySvc)

	// What the transaction itself does differently: its payload, arguments,
	// database access, or anything else no change above explains.
	for _, class := range a.TriggeredClasses {
		switch class {
		case repo.D1CallEdges, repo.D2Egress, repo.D5Libraries, repo.D3Latency:
			continue
		}
		if class == repo.D4ArgsReturns && calleeArgs || class == repo.D6DBAccess && calleeQueries {
			continue
		}
		b := r.behavior(caller)
		touched[b] = true
		if class == repo.D7PayloadSize && b.setPayload(ev) {
			continue
		}
		if class == repo.D6DBAccess && len(ev.DB.New) > 0 {
			for _, q := range ev.DB.New {
				b.addDetail(newQueryDetail + queryName(q.Op, q.Table))
			}
			continue
		}
		b.addDetail(behaviorLabel(class))
	}
	if len(touched) == 0 {
		b := r.behavior(caller)
		b.addDetail(AnomalySummary(a.Summary, a.TriggeredClasses))
		touched[b] = true
	}
	for c := range touched {
		c.count(a.Occurrences, 0, a.MaxScore, status)
		c.addFinding(repo.AnomalyFindingKey(a.TransactionID, a.Signature))
	}
}

// addCalleeSites puts each function a newly called service already runs under
// the call that reaches it: the function is in the trace because of the call,
// not because the release's own code changed shape. It reports whether that
// explains every argument deviation of the trace.
func (r *releaseChanges) addCalleeSites(sites []evidenceSite, callBySvc map[string]*releaseChange) bool {
	explained := len(sites) > 0
	for _, s := range sites {
		placed := false
		for _, svc := range slices.Sorted(maps.Keys(callBySvc)) {
			if r.known(svc).Sites[s.Site] {
				// A known function called with new arguments is new behaviour of the callee.
				callBySvc[svc].addDownstream("function "+siteName(s.Site), s.Kind == evidenceNewSite, "")
				placed = true
				break
			}
		}
		explained = explained && placed
	}
	return explained
}

// addCalleeQueries puts each database access a newly called service already
// makes under the call that reaches it, as addCalleeSites does for functions.
// It reports whether that explains every new access of the trace.
func (r *releaseChanges) addCalleeQueries(queries []evidenceQuery, callBySvc map[string]*releaseChange) bool {
	explained := len(queries) > 0
	for _, q := range queries {
		name := queryName(q.Op, q.Table)
		placed := false
		for _, svc := range slices.Sorted(maps.Keys(callBySvc)) {
			if r.known(svc).Queries[name] {
				callBySvc[svc].addDownstream("query "+name, true, "")
				placed = true
				break
			}
		}
		explained = explained && placed
	}
	return explained
}

// newQueryDetail prefixes a database access the release's own code makes, e.g.
// "New database query SELECT accounts".
const newQueryDetail = "New database query "

// siteName drops the package from a function, e.g.
// "com.rowan.account.web.AccountController.getAccount" -> "AccountController.getAccount".
func siteName(site string) string {
	parts := strings.Split(site, ".")
	return strings.Join(parts[max(0, len(parts)-2):], ".")
}

// inCluster reports whether a host names a service in the cluster: a cluster
// DNS name, or a service Insights has seen.
func (r *releaseChanges) inCluster(host string) bool {
	if strings.HasSuffix(host, ".svc.cluster.local") || strings.HasSuffix(host, ".svc") {
		return true
	}
	return len(r.known(hostService(host)).Operations) > 0
}

// behaviorLabel says what changed about a transaction, for the release view.
func behaviorLabel(class repo.DeviationClass) string {
	switch class {
	case repo.D4ArgsReturns:
		return "Arguments or return values changed shape"
	case repo.D6DBAccess:
		return "New database queries"
	default:
		return risk.ClassLabel(class)
	}
}

// setPayload keeps the payload that grew the most over its learned p99. It
// reports false when the evidence carries no sizes.
func (c *releaseChange) setPayload(ev anomalyEvidence) bool {
	p := ev.Payload
	candidates := []apitypes.ReleasePayload{
		{Direction: apitypes.Request, ObservedBytes: p.Request, BaselineBytes: p.RequestP99},
		{Direction: apitypes.Response, ObservedBytes: p.Response, BaselineBytes: p.ResponseP99},
	}
	found := false
	for _, candidate := range candidates {
		if candidate.ObservedBytes <= 0 || candidate.BaselineBytes <= 0 {
			continue
		}
		found = true
		if cur := c.change.Payload; cur == nil || float64(candidate.ObservedBytes)/float64(candidate.BaselineBytes) > float64(cur.ObservedBytes)/float64(cur.BaselineBytes) {
			chosen := candidate
			c.change.Payload = &chosen
		}
	}
	return found
}

// hostService is the service a cluster DNS name points at, e.g.
// "account-service.rowan.svc.cluster.local" -> "account-service".
func hostService(host string) string {
	return strings.SplitN(host, ".", 2)[0]
}

// serviceOf strips the namespace from a "namespace/service" caller or callee.
func serviceOf(item string) string {
	return item[strings.LastIndex(item, "/")+1:]
}

func (r *releaseChanges) addViolation(g repo.GuardrailViolationGroup, status apitypes.ReleaseChangeStatus) {
	var c *releaseChange
	item := g.Offending
	switch {
	case g.RuleKey == risk.RuleAllowedCallees && g.Service == r.service:
		c = r.callFor(serviceOf(g.Offending))
	case g.RuleKey == risk.RuleAllowedCallers && serviceOf(g.Offending) == r.service:
		c = r.callFor(g.Service)
		r.retarget(c, entryOperation(g.Operation))
	case g.RuleKey == risk.RuleAllowedTransactions && g.Service == r.service:
		// "HTTP\tGET /wires/limits [http.response.status_code=200]"
		kind, rest, _ := strings.Cut(g.Offending, "\t")
		item = rest
		operation, _, _ := strings.Cut(item, " [")
		changeKind, title := newTransaction(repo.TransactionKind(kind))
		c = r.get(changeKind, operation, title+" "+operation, r.service, operation)
	case g.RuleKey == risk.RuleAllowedEgress && g.Service == r.service:
		c = r.get(apitypes.Egress, g.Offending, r.service+" → "+g.Offending, g.Offending, "")
	default:
		c = r.other()
		c.addDetail(ruleLabel(g.RuleKey) + " " + g.Offending + " on " + g.Service)
	}
	key := g.Service + "\x00" + string(g.RuleKey) + "\x00" + g.Offending
	if !c.guardrails[key] {
		c.guardrails[key] = true
		c.change.Guardrails = append(c.change.Guardrails, apitypes.ReleaseGuardrailItem{
			Service: g.Service, RuleKey: string(g.RuleKey), RuleLabel: ruleLabel(g.RuleKey), Item: item, Status: status,
		})
	}
	c.count(0, g.Occurrences, g.MaxScore, status)
	c.addFinding(repo.ViolationFindingKey(g.ScopeKey, g.RuleKey, g.Offending))
}

// newTransaction names a new transaction by what serves it: an endpoint for
// HTTP and gRPC, a consumer or producer for messaging, an operation otherwise.
func newTransaction(kind repo.TransactionKind) (apitypes.ReleaseChangeKind, string) {
	switch kind {
	case repo.KindHTTP, repo.KindGRPC:
		return apitypes.Endpoint, "New endpoint"
	case repo.KindConsumer:
		return apitypes.Operation, "New consumer"
	case repo.KindProducer:
		return apitypes.Operation, "New producer"
	default:
		return apitypes.Operation, "New operation"
	}
}

// publishedTopic is the operation of a message the release's own spans
// publish, e.g. "settlements.completed publish": what a call to a broker sends.
func publishedTopic(edges []evidenceEdge, service string) string {
	for _, e := range edges {
		if e.From.Svc == service && e.To.Svc == service && strings.HasSuffix(e.To.Op, " publish") {
			return e.To.Op
		}
	}
	return ""
}

// unlinkedTopic is the topic a call that shows only as in-cluster egress
// publishes to. With several such calls in the trace the evidence does not say
// which one reaches the broker, so it names none.
func (r *releaseChanges) unlinkedTopic(ev anomalyEvidence, linked map[string]*releaseChange) string {
	unlinked := map[string]bool{}
	for _, p := range ev.Egress.New {
		if svc := hostService(p.Host); p.Owner == r.service && r.inCluster(p.Host) && linked[svc] == nil {
			unlinked[svc] = true
		}
	}
	if len(unlinked) != 1 {
		return ""
	}
	return publishedTopic(ev.Edges.New, r.service)
}

// callTo is the one change for a new call from one of the release's endpoints
// to another service, with everything that happened because of it.
func (r *releaseChanges) callTo(caller, service, operation string) *releaseChange {
	c, ok := r.byKey[callKey(caller, service)]
	if !ok {
		c = r.get(apitypes.Call, caller+"\x00"+service, "", service, "")
		c.caller = caller
	}
	r.retarget(c, operation)
	return c
}

// retarget names the operation a call reaches, the first time one is known.
func (r *releaseChanges) retarget(c *releaseChange, operation string) {
	if c.change.TargetOperation == "" {
		c.change.TargetOperation = operation
	}
	c.change.Title = strings.Join(strings.Fields(r.service+" "+c.caller+" → "+c.change.TargetService+" "+c.change.TargetOperation), " ")
}

// callsFrom is every new call the release makes from one of its endpoints.
func (r *releaseChanges) callsFrom(caller string) []*releaseChange {
	var calls []*releaseChange
	for _, k := range slices.Sorted(maps.Keys(r.byKey)) {
		if c := r.byKey[k]; c.change.Kind == apitypes.Call && c.caller == caller {
			calls = append(calls, c)
		}
	}
	return calls
}

func callKey(caller, service string) string {
	return string(apitypes.Call) + "\x00" + caller + "\x00" + service
}

// callFor is a call to the service from any of the release's endpoints, for a
// guardrail item that only names the service.
func (r *releaseChanges) callFor(service string) *releaseChange {
	keys := slices.Sorted(maps.Keys(r.byKey))
	for _, k := range keys {
		if c := r.byKey[k]; c.change.Kind == apitypes.Call && c.change.TargetService == service {
			return c
		}
	}
	return r.callTo("", service, "")
}

// entryOperation drops the identity dimensions from a transaction's operation,
// e.g. "POST /wires [http.response.status_code=202]" -> "POST /wires".
func entryOperation(operation string) string {
	op, _, _ := strings.Cut(operation, " [")
	return op
}

// AddTransactionBehavior adds one of a service's transactions to what it is
// known to do, with the status code it answers that operation with.
func AddTransactionBehavior(b *ServiceBehavior, operation string) {
	b.Operations[operation] = true
	op, dims, ok := strings.Cut(operation, " [")
	if !ok {
		return
	}
	for _, dim := range strings.Split(strings.TrimSuffix(dims, "]"), ",") {
		if code, ok := strings.CutPrefix(strings.TrimSpace(dim), "http.response.status_code="); ok && !slices.Contains(b.Responses[op], code) {
			b.Responses[op] = append(b.Responses[op], code)
		}
	}
}

// AddBaselineBehavior adds one of a service's baseline classes to what it is
// known to do.
func AddBaselineBehavior(b *ServiceBehavior, class repo.BaselineClass) {
	switch class.Class {
	case repo.D1CallEdges:
		var data struct {
			Edges []evidenceEdge `json:"edges"`
		}
		if json.Unmarshal(class.Data, &data) == nil {
			for _, e := range data.Edges {
				b.Edges[EdgeKey(e.From.Svc, e.From.Op, e.To.Svc, e.To.Op)] = true
			}
		}
	case repo.D2Egress:
		var data struct {
			Peers []evidencePeer `json:"peers"`
		}
		if json.Unmarshal(class.Data, &data) == nil {
			for _, p := range data.Peers {
				b.Peers[PeerKey(p.Host, p.Port)] = true
			}
		}
	case repo.D4ArgsReturns:
		var data struct {
			Sites map[string]json.RawMessage `json:"sites"`
		}
		if json.Unmarshal(class.Data, &data) == nil {
			for site := range data.Sites {
				b.Sites[site] = true
			}
		}
	case repo.D6DBAccess:
		var data struct {
			Accesses []evidenceQuery `json:"accesses"`
		}
		if json.Unmarshal(class.Data, &data) == nil {
			for _, q := range data.Accesses {
				if name := queryName(q.Op, q.Table); name != "" {
					b.Queries[name] = true
				}
			}
		}
	case repo.D5Libraries:
		var data struct {
			Libs []evidenceLibrary `json:"libs"`
		}
		if json.Unmarshal(class.Data, &data) == nil {
			for _, l := range data.Libs {
				b.Libraries[l.NS] = true
			}
		}
	}
}
