package engine

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/odigos-io/odigos/insights/internal/engine/semconv"
)

const (
	// maxTraceText bounds the text of one trace, so a round's sampled
	// requests stay small in memory and in the model's request.
	maxTraceText = 6 << 10
	// maxTraceValue is the longest name or attribute value shown, in runes.
	maxTraceValue = 160
)

// traceResourceKeys are the resource attributes a trace text shows: the ones
// that say where it ran.
var traceResourceKeys = []string{
	semconv.ServiceName, semconv.ServiceVersion,
	semconv.K8SNamespaceName, semconv.K8SDeploymentName, semconv.K8SStatefulSetName, semconv.K8SDaemonSetName,
	semconv.K8SPodName, semconv.K8SContainerName, semconv.ContainerImageTag,
	semconv.TelemetryDistroName, semconv.TelemetryDistroVersion,
}

var (
	digitRun  = regexp.MustCompile(`[0-9]+`)
	bareValue = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)
)

// traceNode is a span of an invocation, or a group of sibling spans of one
// shape, as the trace text shows it. A group shows its slowest member and that
// member's subtree.
type traceNode struct {
	span  *Span
	keys  []string
	depth int
	// count is the group's members, 1 for a span.
	count   int
	totalUs int64
	maxUs   int64
	// firstUs and lastUs are the earliest and latest start of the members,
	// after the entry's start.
	firstUs, lastUs int64
	// spans is the spans in the members' subtrees.
	spans int
	// distinct is how many values an attribute has across the members, when
	// more than one.
	distinct map[string]int
	shape    uint64
	children []*traceNode
	// cut and cutUs are the spans the size cap removed below the node and
	// the time of the lines they were on.
	cut   int
	cutUs int64
	// removed is whether the size cap removed the node.
	removed bool
	// called is whether the node is the server span of another service that
	// a client span of the invocation called: one line, without its subtree,
	// not counted in spans.
	called bool
}

// invocationText renders the invocation as indented text, one line per span
// or group of sibling spans of one shape, within maxTraceText bytes. It is
// "" when the invocation is its entry alone.
func invocationText(traceID string, sub *Trace) string {
	r := traceRender{sampledInvocation: newSampledInvocation(sub)}
	root := r.build(sub.Root, 0)
	if len(root.children) == 0 {
		return ""
	}
	r.common = commonAttrs(r.below)
	header := r.header(traceID, sub, root.spans)
	r.shrink(root, maxTraceText-len(header))
	var b strings.Builder
	b.WriteString(header)
	r.write(&b, root)
	text := b.String()
	// The entry's line, which the cap cannot remove, can still be too long.
	if len(text) > maxTraceText {
		const cut = "…\n"
		text = strings.ToValidUTF8(text[:maxTraceText-len(cut)], "") + cut
	}
	return text
}

type traceRender struct {
	sampledInvocation
	// below is every span under the entry.
	below []*Span
	// common is the attributes every span under the entry has, shown once.
	common map[string]string
}

// build is the node of s, its subtree built with each set of sibling spans
// of one shape collapsed into a group.
func (r *traceRender) build(s *Span, depth int) *traceNode {
	dur := spanMicros(s)
	at := int64((s.StartUnix - r.entry.StartUnix) / uint64(time.Microsecond))
	n := &traceNode{span: s, keys: traceAttrKeys(s), depth: depth, count: 1, totalUs: dur, maxUs: dur, firstUs: at, lastUs: at, spans: 1}
	children := r.children(s)
	slices.SortStableFunc(children, func(a, b *Span) int { return cmp.Compare(a.StartUnix, b.StartUnix) })
	for _, c := range children {
		r.below = append(r.below, c)
		cn := r.build(c, depth+1)
		n.children = append(n.children, cn)
		n.spans += cn.spans
	}
	for _, c := range r.calledServers(s) {
		cdur := spanMicros(c)
		cat := int64((c.StartUnix - r.entry.StartUnix) / uint64(time.Microsecond))
		cn := &traceNode{span: c, depth: depth + 1, count: 1, totalUs: cdur, maxUs: cdur, firstUs: cat, lastUs: cat, called: true}
		cn.shape = shapeOf(cn)
		n.children = append(n.children, cn)
	}
	n.children = collapse(n.children)
	n.shape = shapeOf(n)
	return n
}

// calledServers are the server spans of other services that s, a client span
// of the invocation, called directly, within the entry's time: where the
// call's time went on the other side of it.
func (r *traceRender) calledServers(s *Span) []*Span {
	if s.Kind != tracepb.Span_SPAN_KIND_CLIENT {
		return nil
	}
	var out []*Span
	for _, c := range s.Children {
		if c.Kind == tracepb.Span_SPAN_KIND_SERVER && c.Service != s.Service && !r.in[c] &&
			c.StartUnix >= r.entry.StartUnix && c.StartUnix <= r.entry.EndUnix {
			out = append(out, c)
		}
	}
	return out
}

// collapse groups the nodes of one shape, in the order each shape first
// starts.
func collapse(nodes []*traceNode) []*traceNode {
	groups := map[uint64][]*traceNode{}
	var order []uint64
	for _, n := range nodes {
		if groups[n.shape] == nil {
			order = append(order, n.shape)
		}
		groups[n.shape] = append(groups[n.shape], n)
	}
	if len(order) == len(nodes) {
		return nodes
	}
	out := make([]*traceNode, 0, len(order))
	for _, shape := range order {
		out = append(out, group(groups[shape]))
	}
	return out
}

// group is members, spans of one shape, as one node.
func group(members []*traceNode) *traceNode {
	if len(members) == 1 {
		return members[0]
	}
	g := *members[0]
	values := map[string]map[string]bool{}
	g.count, g.totalUs, g.spans = 0, 0, 0
	for _, m := range members {
		if m.maxUs > g.maxUs {
			g.span, g.keys, g.maxUs, g.children = m.span, m.keys, m.maxUs, m.children
		}
		g.count++
		g.totalUs += m.totalUs
		g.spans += m.spans
		g.firstUs, g.lastUs = min(g.firstUs, m.firstUs), max(g.lastUs, m.lastUs)
		for _, k := range m.keys {
			if values[k] == nil {
				values[k] = map[string]bool{}
			}
			values[k][m.span.SpanAttrs[k]] = true
		}
	}
	for k, vs := range values {
		if len(vs) > 1 {
			if g.distinct == nil {
				g.distinct = map[string]int{}
			}
			g.distinct[k] = len(vs)
		}
	}
	return &g
}

// queryText is s's query text without the quotes and parentheses some
// drivers wrap it in.
func queryText(s *Span) string {
	return strings.TrimLeft(firstNonEmpty(s.Attr(semconv.DBQueryText), s.Attr(semconv.LegacyDBStatement)), "\"'`( \t\r\n")
}

// shapeOf hashes what makes sibling spans the same work: kind, name with its
// numbers removed, attribute keys, failing or not, the values that name a
// query, route, destination or function, and the shapes of its children.
func shapeOf(n *traceNode) uint64 {
	s := n.span
	h := fnv.New64a()
	write := func(v string) {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	write(s.Kind.String())
	if n.called {
		write(s.Service)
	}
	write(digitRun.ReplaceAllString(s.Name, "#"))
	for _, k := range n.keys {
		write(k)
	}
	write(strconv.FormatBool(s.StatusCode == tracepb.Status_STATUS_CODE_ERROR))
	write(normalizeQuery(queryText(s)))
	write(s.Attr(semconv.DBQuerySummary))
	write(s.Attr(semconv.URLTemplate))
	write(firstNonEmpty(s.Attr(semconv.MessagingDestinationTemplate), s.Attr(semconv.MessagingDestinationName)))
	write(s.Attr(semconv.RPCMethod))
	write(d4SiteOf(s))
	children := make([][2]uint64, len(n.children))
	for i, c := range n.children {
		children[i] = [2]uint64{c.shape, uint64(c.count)}
	}
	slices.SortFunc(children, func(a, b [2]uint64) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	for _, c := range children {
		h.Write(binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, c[0]), c[1]))
	}
	return h.Sum64()
}

// shownOdigosAttrs are the odigos.* span attributes a trace text shows: they
// describe what the application did, not Odigos's bookkeeping.
var shownOdigosAttrs = []string{"odigos.http.connection.reused"}

// traceAttrKeys is the keys of the span attributes a trace text shows, sorted.
// Odigos's own attributes are bookkeeping, not what the application did,
// except shownOdigosAttrs.
func traceAttrKeys(s *Span) []string {
	keys := slices.Sorted(maps.Keys(s.SpanAttrs))
	return slices.DeleteFunc(keys, func(k string) bool {
		return strings.HasPrefix(k, "odigos.") && !slices.Contains(shownOdigosAttrs, k)
	})
}

// commonAttrs is the shown attributes all of spans carry with one value, when
// there are at least two spans.
func commonAttrs(spans []*Span) map[string]string {
	if len(spans) < 2 {
		return nil
	}
	common := map[string]string{}
	for _, k := range traceAttrKeys(spans[0]) {
		common[k] = spans[0].SpanAttrs[k]
	}
	for _, s := range spans[1:] {
		maps.DeleteFunc(common, func(k, v string) bool { return s.SpanAttrs[k] != v })
	}
	return common
}

func (r *traceRender) header(traceID string, sub *Trace, spans int) string {
	e := sub.Root
	var b strings.Builder
	fmt.Fprintf(&b, "trace %s service=%s entry=%s %sms spans=%d", traceID, traceValue(e.Service), strconv.Quote(cutMiddle(e.Name)), formatMs(spanMicros(e)), spans)
	if dropped := len(sub.ServiceInvocationSpans) - spans; dropped > 0 {
		fmt.Fprintf(&b, " droppedOutsideEntry=%d", dropped)
	}
	b.WriteString("\nresource:")
	for _, k := range traceResourceKeys {
		if v := e.ResourceAttrs[k]; v != "" {
			b.WriteString(" " + k + "=" + traceValue(v))
		}
	}
	b.WriteByte('\n')
	if len(r.common) > 0 {
		b.WriteString("on every span below the entry:")
		for _, k := range slices.Sorted(maps.Keys(r.common)) {
			b.WriteString(" " + k + "=" + traceValue(r.common[k]))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// line is n's line of text.
func (r *traceRender) line(n *traceNode) string {
	s := n.span
	var b strings.Builder
	b.WriteString(strings.Repeat("  ", n.depth))
	if n.count > 1 {
		fmt.Fprintf(&b, "x%d ", n.count)
	}
	b.WriteString(strings.ToLower(shortKind(s.Kind)))
	b.WriteString(" " + strconv.Quote(cutMiddle(s.Name)))
	if n.count > 1 {
		fmt.Fprintf(&b, " total=%sms avg=%sms max=%sms", formatMs(n.totalUs), formatMs(n.totalUs/int64(n.count)), formatMs(n.maxUs))
		if n.spans > n.count {
			fmt.Fprintf(&b, " spans=%d", n.spans)
		}
		fmt.Fprintf(&b, " @%s..%s", formatMs(n.firstUs), formatMs(n.lastUs))
	} else {
		fmt.Fprintf(&b, " %sms @%s", formatMs(n.totalUs), formatMs(n.firstUs))
	}
	if n.called {
		b.WriteString(" service=" + traceValue(s.Service))
	}
	if s.StatusCode != tracepb.Status_STATUS_CODE_UNSET {
		b.WriteString(" " + strings.TrimPrefix(s.StatusCode.String(), "STATUS_CODE_"))
		if s.StatusMessage != "" {
			b.WriteString(" " + strconv.Quote(cutMiddle(s.StatusMessage)))
		}
	}
	for _, k := range n.keys {
		v := s.SpanAttrs[k]
		if cv, ok := r.common[k]; ok && cv == v && n.depth > 0 {
			continue
		}
		b.WriteString(" " + k + "=" + traceValue(v))
	}
	if len(n.distinct) > 0 {
		b.WriteString(" distinct[")
		for i, k := range slices.Sorted(maps.Keys(n.distinct)) {
			if i > 0 {
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "%s=%d", k, n.distinct[k])
		}
		b.WriteByte(']')
	}
	if n.cut > 0 {
		fmt.Fprintf(&b, " [+%d spans cut, %sms]", n.cut, formatMs(n.cutUs))
	}
	b.WriteByte('\n')
	return b.String()
}

func (r *traceRender) write(b *strings.Builder, n *traceNode) {
	b.WriteString(r.line(n))
	for _, c := range n.children {
		if !c.removed {
			r.write(b, c)
		}
	}
}

// shrink removes lines under root until its text fits in limit bytes: the
// line with the least total time first, the deepest on ties, and only a line
// with no line left under it. Each removed line is counted on its parent's.
func (r *traceRender) shrink(root *traceNode, limit int) {
	size := 0
	parent := map[*traceNode]*traceNode{}
	var nodes []*traceNode
	var walk func(n *traceNode)
	walk = func(n *traceNode) {
		size += len(r.line(n))
		for _, c := range n.children {
			parent[c] = n
			nodes = append(nodes, c)
			walk(c)
		}
	}
	walk(root)
	slices.SortStableFunc(nodes, func(a, b *traceNode) int {
		return cmp.Or(cmp.Compare(a.totalUs, b.totalUs), cmp.Compare(b.depth, a.depth))
	})
	leaf := func(n *traceNode) bool {
		return !slices.ContainsFunc(n.children, func(c *traceNode) bool { return !c.removed })
	}
	// A parent becomes a leaf once its children are removed, so the nodes
	// are passed over again until nothing more can be removed.
	for removed := true; removed && size > limit; {
		removed = false
		for _, n := range nodes {
			if size <= limit {
				return
			}
			if n.removed || !leaf(n) {
				continue
			}
			p := parent[n]
			size -= len(r.line(n)) + len(r.line(p))
			n.removed = true
			p.cut += n.spans
			p.cutUs += n.totalUs
			size += len(r.line(p))
			removed = true
		}
	}
}

// traceValue is v cut to maxTraceValue runes, quoted unless it is a bare
// token.
func traceValue(v string) string {
	v = cutMiddle(v)
	if bareValue.MatchString(v) {
		return v
	}
	return strconv.Quote(v)
}

// cutMiddle is v on one line, cut to maxTraceValue runes by removing its
// middle: the start and the end of a query or a message say the most.
func cutMiddle(v string) string {
	v = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, v)
	runes := []rune(v)
	if len(runes) <= maxTraceValue {
		return v
	}
	head := maxTraceValue * 2 / 3
	return string(runes[:head]) + "…(" + strconv.Itoa(len(runes)) + ")…" + string(runes[len(runes)-(maxTraceValue-head):])
}

// formatMs is us in milliseconds with three significant digits, more for
// 100 ms and above.
func formatMs(us int64) string {
	ms := float64(us) / 1000
	prec := 3
	switch {
	case ms >= 100:
		prec = 0
	case ms >= 10:
		prec = 1
	case ms >= 1:
		prec = 2
	}
	return strconv.FormatFloat(ms, 'f', prec, 64)
}
