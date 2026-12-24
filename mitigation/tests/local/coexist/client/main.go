// client checks a coexist server that is traced, enforced on, or both. It
// sends requests that carry a trace of their own, and judges each by three
// things: the server's answer, the spans the tracer wrote for that trace, and
// the events the agent logged. It prints one table row, and what went wrong
// under it. Exits 1 when a check failed.
//
//	client [-trace] [-enforce] ...   what is attached, and so what to expect
//	client -header                   the table's header
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type call struct {
	Limit      int
	Authorized bool
	Max        int
	Lookup     string
	Down       struct {
		Traceparent []string
		UserAgents  int
		Mode        string
	}
}

type span struct {
	Trace, ID, Parent, Name, Kind string
	Start, End                    int64
}

// columns are the checks, in the order of the table.
var columns = []string{"trace", "set", "skip", "field", "same-none", "same-set", "same-skip", "same-next", "write-set", "write-skip", "events", "burst", "kafka", "served", "alive"}

var (
	base     = flag.String("url", "http://127.0.0.1:18080", "server address")
	trace    = flag.Bool("trace", false, "the tracer is attached")
	enforce  = flag.Bool("enforce", false, "the agent is attached")
	spans    = flag.String("spans", "", "the tracer's spans file")
	agentLog = flag.String("agent-log", "", "the agent's log")
	pid      = flag.Int("pid", 0, "the server's process")
	label    = flag.String("label", "", "the row's label")
	burst    = flag.Int("burst", 1000, "requests in the burst")
	kafka    = flag.Bool("kafka", false, "check a Kafka message, and nothing else")
	serve    = flag.String("serve-until", "", "send requests until this file exists, and check only that each is served")
	header   = flag.Bool("header", false, "print the table's header")
)

func main() {
	flag.Parse()
	if *header {
		fmt.Printf("%-44s %s\n", "", strings.Join(columns, " "))
		return
	}
	c := &checker{result: map[string][]error{}, sent: map[string]int{}}
	c.logStart = size(*agentLog)
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	if err := alive(hc); err != nil {
		fmt.Printf("%-44s DEAD\n", *label)
		os.Exit(1)
	}
	if *kafka {
		// Which bytes of WASP's memory a message gets is down to its CPU.
		for range 20 {
			c.fail("kafka", produce(hc))
		}
	} else if *serve != "" {
		c.serve(hc)
	} else {
		c.run(hc)
	}
	c.fail("alive", alive(hc))

	failed := false
	row := fmt.Sprintf("%-44s", *label)
	var why []string
	for _, col := range columns {
		v := "ok"
		if errs := c.result[col]; len(errs) > 0 {
			v, failed = "FAIL", true
			why = append(why, fmt.Sprintf("     %s: %d failed, first: %v", col, len(errs), strings.ReplaceAll(errs[0].Error(), "\n", "; ")))
		} else if skipped(col) {
			v = "-"
		}
		row += fmt.Sprintf(" %-*s", len(col), v)
	}
	fmt.Println(row)
	for _, w := range why {
		fmt.Println(w)
	}
	if failed {
		os.Exit(1)
	}
}

// skipped reports whether a column says nothing about what is attached.
func skipped(col string) bool {
	switch {
	case col == "alive":
		return false
	case *kafka || *serve != "":
		return !(*kafka && col == "kafka" || *serve != "" && col == "served")
	case col == "kafka" || col == "served":
		return true
	}
	return !*trace && col == "trace" || !*enforce && col == "events"
}

type checker struct {
	mu       sync.Mutex
	result   map[string][]error
	sent     map[string]int // requests that match a rule, by rule
	logStart int64
}

func (c *checker) fail(col string, err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.result[col] = append(c.result[col], err)
}

// request is one /call and what is expected of it.
type request struct {
	col             string
	n, m            int
	user, key, mode string
	traceID, parent string
	sentAt          time.Time
	got             call
}

func (c *checker) do(hc *http.Client, r *request) error {
	r.traceID, r.parent = randHex(16), randHex(8)
	q := url.Values{"n": {fmt.Sprint(r.n)}, "m": {fmt.Sprint(r.m)}, "user": {r.user}, "key": {r.key}, "mode": {r.mode}}
	req, err := http.NewRequest(http.MethodGet, *base+"/call?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Traceparent", "00-"+r.traceID+"-"+r.parent+"-01")
	c.mu.Lock()
	for rule, match := range map[string]bool{
		"set-arg": r.n > 100, "set-field": r.m > 100, "skip": r.user == "mallory",
		"same-set": strings.Contains(r.key, ".."), "same-skip": r.key == "skip",
		"write-set": r.mode == "set", "write-skip": r.mode == "skip",
	} {
		if match {
			c.sent[rule]++
		}
	}
	c.mu.Unlock()
	r.sentAt = time.Now()
	return getJSON(hc, req, &r.got)
}

func getJSON(hc *http.Client, req *http.Request, out any) error {
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}

// answer checks what the server answered r.
func (r *request) answer() error {
	number := func(n int, clamped bool) int {
		if clamped && n > 100 {
			n = 100
		}
		return len(fmt.Sprint(n))*1_000_000 + n
	}
	lookup := fmt.Sprintf("value of %q", r.key)
	userAgents, mode := 1, r.mode
	if *enforce {
		switch {
		case r.key == "skip":
			lookup = ""
		case strings.Contains(r.key, ".."):
			lookup = `value of ""`
		}
		switch r.mode {
		case "set":
			userAgents = 2
		case "skip":
			mode = ""
		}
	}
	var errs []error
	want := func(what string, got, want any) {
		if got != want {
			errs = append(errs, fmt.Errorf("%s = %v, want %v", what, got, want))
		}
	}
	want("limit", r.got.Limit, number(r.n, *enforce))
	want("max", r.got.Max, number(r.m, *enforce))
	want("authorized", r.got.Authorized, !*enforce || r.user != "mallory")
	want("lookup", r.got.Lookup, lookup)
	want("user agents", r.got.Down.UserAgents, userAgents)
	want("X-Mode", r.got.Down.Mode, mode)
	return errors.Join(errs...)
}

// traced checks r's spans: the server's, the client's and /down's, each the
// child of the one before; that /down got the client span's context, which the
// tracer writes into the process; and main.lookup's span under the server's.
func (r *request) traced(all map[string][]span) error {
	if !*trace {
		if n := len(r.got.Down.Traceparent); n != 0 {
			return fmt.Errorf("%d traceparent headers without a tracer", n)
		}
		return nil
	}
	ss := all[r.traceID]
	byID := map[string]span{}
	for _, s := range ss {
		byID[s.ID] = s
	}
	find := func(kind, name, parent string) (span, error) {
		var near []string
		for _, s := range ss {
			if s.Kind == kind && (name == "" || s.Name == name) {
				if s.Parent == parent {
					return s, nil
				}
				near = append(near, fmt.Sprintf("%s has parent %s (in the trace: %v)", s.Name, s.Parent, byID[s.Parent].ID != ""))
			}
		}
		return span{}, fmt.Errorf("no %s %s span under %s among %d spans: %s", kind, name, parent, len(ss), strings.Join(near, "; "))
	}
	server, err := find("Server", "", r.parent)
	if err != nil {
		return err
	}
	client, err := find("Client", "", server.ID)
	if err != nil {
		return err
	}
	if want := "00-" + r.traceID + "-" + client.ID + "-01"; !slices.Equal(r.got.Down.Traceparent, []string{want}) {
		return fmt.Errorf("/down got traceparent %q, want %s", r.got.Down.Traceparent, want)
	}
	if _, err := find("Server", "", client.ID); err != nil {
		return err
	}
	if r.key == "skip" && *enforce {
		return nil // main.lookup did not run, so it has no span
	}
	lookup, err := find("Internal", "main.lookup", server.ID)
	if err != nil {
		return err
	}
	if lookup.Start < server.Start || lookup.End > server.End {
		return fmt.Errorf("main.lookup's span is %v long and starts %v before the server span",
			time.Duration(lookup.End-lookup.Start), time.Duration(server.Start-lookup.Start))
	}
	return nil
}

func (c *checker) run(hc *http.Client) {
	plain := func(col string) *request {
		return &request{col: col, n: 1, m: 1, user: "alice", key: "k", mode: "none"}
	}
	with := func(r *request, f func(*request)) *request { f(r); return r }

	reqs := []*request{
		plain("trace"),
		with(plain("set"), func(r *request) { r.n = 1000 }),
		with(plain("skip"), func(r *request) { r.user = "mallory" }),
		with(plain("field"), func(r *request) { r.m = 2000 }),
		plain("same-none"),
		with(plain("same-set"), func(r *request) { r.key = "../etc" }),
		with(plain("write-set"), func(r *request) { r.mode = "set" }),
		with(plain("write-skip"), func(r *request) { r.mode = "skip" }),
	}
	send := func(hc *http.Client, r *request) bool {
		err := c.do(hc, r)
		c.fail(r.col, err)
		return err == nil
	}
	var done []*request
	for _, r := range reqs {
		if send(hc, r) {
			done = append(done, r)
		}
	}
	// One connection is one goroutine in the server: the call after a skip
	// runs on the goroutine whose main.lookup never returned.
	one := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 1}}
	for range 3 {
		skip := with(plain("same-skip"), func(r *request) { r.key = "skip" })
		if send(one, skip) {
			done = append(done, skip)
		}
		time.Sleep(20 * time.Millisecond)
		if next := plain("same-next"); send(one, next) {
			done = append(done, next)
		}
	}
	one.CloseIdleConnections()

	// Every shape at once, on more connections than CPUs.
	work := make(chan *request)
	var wg sync.WaitGroup
	for range 48 {
		wg.Go(func() {
			for r := range work {
				if send(hc, r) {
					c.mu.Lock()
					done = append(done, r)
					c.mu.Unlock()
				}
			}
		})
	}
	for i := range *burst {
		work <- mixed("burst", i)
	}
	close(work)
	wg.Wait()

	for _, r := range done {
		c.fail(r.col, r.answer())
	}
	c.spansOf(done)
	c.events()
}

func alive(hc *http.Client) error {
	req, err := http.NewRequest(http.MethodGet, *base+"/down", nil)
	if err != nil {
		return err
	}
	return getJSON(hc, req, &struct{}{})
}

// produce has the server send a Kafka message, and checks its headers: the
// tracer's traceparent when there is a tracer, none otherwise.
func produce(hc *http.Client) error {
	req, err := http.NewRequest(http.MethodGet, *base+"/produce", nil)
	if err != nil {
		return err
	}
	id := randHex(16)
	req.Header.Set("Traceparent", "00-"+id+"-"+randHex(8)+"-01")
	var headers map[string]string
	if err := getJSON(hc, req, &headers); err != nil {
		return err
	}
	if !*trace {
		if len(headers) != 0 {
			return fmt.Errorf("the message has headers %q without a tracer", headers)
		}
		return nil
	}
	if !regexp.MustCompile("^00-"+id+"-[0-9a-f]{16}-01$").MatchString(headers["traceparent"]) || len(headers) != 1 {
		return fmt.Errorf("the message has headers %q, want a traceparent of trace %s", headers, id)
	}
	return nil
}

// mixed is the i-th of requests that match every combination of rules.
func mixed(col string, i int) *request {
	return &request{
		col: col, n: []int{1, 1000}[i%2], m: []int{1, 2000}[i/6%2], user: []string{"alice", "mallory"}[i/2%2],
		key: []string{"k", "../etc", "k2"}[i%3], mode: []string{"none", "set", "skip"}[i/3%3],
	}
}

// serve sends requests while a side attaches or stops. What each request
// should look like is open then, but it must be served.
func (c *checker) serve(hc *http.Client) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
					c.fail("served", c.do(hc, mixed("served", i)))
				}
			}
		})
	}
	for {
		if _, err := os.Stat(*serve); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	close(done)
	wg.Wait()
}

// spansOf checks the spans of the requests, waiting for those still on their way.
func (c *checker) spansOf(rs []*request) {
	deadline := time.Now().Add(4 * time.Second)
	for {
		all := readSpans()
		var failed []*request
		for _, r := range rs {
			if r.traced(all) != nil {
				failed = append(failed, r)
			}
		}
		if len(failed) == 0 {
			return
		}
		if time.Now().After(deadline) {
			for _, r := range failed {
				c.fail(r.col, r.traced(all))
			}
			return
		}
		rs = failed
		time.Sleep(200 * time.Millisecond)
	}
}

func readSpans() map[string][]span {
	all := map[string][]span{}
	f, err := os.Open(*spans)
	if err != nil {
		return all
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		var sp span
		if json.Unmarshal(s.Bytes(), &sp) == nil {
			all[sp.Trace] = append(all[sp.Trace], sp)
		}
	}
	return all
}

// repeats are the rules that may act more often than requests match them: Go
// runs a function's entry again after it grew the stack, and only write-set
// matches again then.
var repeats = map[string]bool{"write-set": true}

// events checks that the agent logged one event per request a rule matched,
// all of them acted.
func (c *checker) events() {
	if !*enforce {
		return
	}
	var got map[string]int
	var bad map[string]int
	var unequal []string
	for range 20 {
		got, bad = c.readEvents()
		unequal = nil
		for rule, n := range c.sent {
			if got[rule] != n && (!repeats[rule] || got[rule] < n) {
				unequal = append(unequal, fmt.Sprintf("%s acted %d times for %d requests", rule, got[rule], n))
			}
		}
		if len(unequal) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(bad) > 0 {
		unequal = append(unequal, fmt.Sprintf("actions that failed, by rule and status: %v", bad))
	}
	if len(unequal) > 0 {
		slices.Sort(unequal)
		c.fail("events", errors.New(strings.Join(unequal, ", ")))
	}
}

func (c *checker) readEvents() (acted, failed map[string]int) {
	acted, failed = map[string]int{}, map[string]int{}
	f, err := os.Open(*agentLog)
	if err != nil {
		return acted, failed
	}
	defer f.Close()
	if _, err := f.Seek(c.logStart, io.SeekStart); err != nil {
		return acted, failed
	}
	for s := bufio.NewScanner(f); s.Scan(); {
		var l struct {
			Msg, Rule string
			Pid       int
			Status    int
		}
		if json.Unmarshal(s.Bytes(), &l) != nil || l.Pid != *pid {
			continue
		}
		switch l.Msg {
		case "acted":
			acted[strings.TrimPrefix(l.Rule, "coexist/")]++
		case "action failed":
			failed[fmt.Sprintf("%s %d", strings.TrimPrefix(l.Rule, "coexist/"), l.Status)]++
		}
	}
	return acted, failed
}

func size(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
