// server is the HTTP service both sides work on: odiglet's Go instrumentation
// traces it while the mitigation agent enforces rules on it.
//
//	GET /call?n=&m=&user=&key=&mode=   calls each function a rule hooks, then /down
//	GET /down                          what the request it got looks like
//	GET /produce                       sends a Kafka message through an in-process transport
//
// Every function a rule hooks calls another one, so that it starts with Go's
// stack check: WASP needs that at a function's entry.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"

	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/protocol/metadata"
	"github.com/segmentio/kafka-go/protocol/produce"
)

// Call is /call's answer. The client has the same type.
type Call struct {
	Limit      int
	Authorized bool
	Max        int
	Lookup     string
	Down       Down
}

// Down is what /down saw of the request /call sent it.
type Down struct {
	Traceparent []string
	UserAgents  int
	Mode        string
}

type settings struct{ Max int }

//go:noinline
func limit(n int) int { return len(strconv.Itoa(n))*1_000_000 + n }

//go:noinline
func authorize(user string) bool { return fmt.Sprint(user) != "" }

//go:noinline
func apply(s *settings) int { return len(strconv.Itoa(s.Max))*1_000_000 + s.Max }

//go:noinline
func lookup(key string) string { return "value of " + strconv.Quote(key) }

var client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}

func main() {
	addr := flag.String("addr", "127.0.0.1:18080", "listen address")
	flag.Parse()

	http.HandleFunc("/call", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("n"))
		m, _ := strconv.Atoi(q.Get("m"))
		out := Call{
			Limit:      limit(n),
			Authorized: authorize(q.Get("user")),
			Max:        apply(&settings{Max: m}),
			Lookup:     lookup(q.Get("key")),
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://"+*addr+"/down", nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		req.Header.Set("User-Agent", "coexist")
		req.Header.Set("X-Mode", q.Get("mode"))
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			http.Error(w, fmt.Sprintf("/down answered %s: %s", resp.Status, body), http.StatusBadGateway)
			return
		}
		if err := json.NewDecoder(resp.Body).Decode(&out.Down); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = json.NewEncoder(w).Encode(out)
	})
	http.HandleFunc("/down", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Down{
			Traceparent: r.Header.Values("Traceparent"),
			UserAgents:  len(r.Header.Values("User-Agent")),
			Mode:        r.Header.Get("X-Mode"),
		})
	})
	http.HandleFunc("/produce", func(w http.ResponseWriter, r *http.Request) {
		headers, err := produceOne(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(headers)
	})
	log.Printf("listening on %s, pid %d", *addr, os.Getpid())
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// produceOne writes one message and returns the headers the broker would get.
func produceOne(ctx context.Context) (map[string]string, error) {
	t := &broker{headers: map[string]string{}}
	w := &kafka.Writer{Addr: t, Topic: "t", Transport: t, BatchSize: 1}
	defer w.Close()
	err := w.WriteMessages(ctx, kafka.Message{Value: []byte("v")})
	return t.headers, err
}

// broker answers a kafka.Writer in-process. Before it reads a message, as if
// the message had waited in a batch, it calls apply often enough for the
// agent's writes to go once through all of WASP's direct-write area of a CPU:
// 32 KiB, 8 bytes a write.
type broker struct{ headers map[string]string }

func (*broker) Network() string { return "tcp" }
func (*broker) String() string  { return "127.0.0.1:9092" }

func (b *broker) RoundTrip(_ context.Context, _ net.Addr, req kafka.Request) (kafka.Response, error) {
	switch req := req.(type) {
	case *metadata.Request:
		return &metadata.Response{
			Brokers: []metadata.ResponseBroker{{NodeID: 1, Host: "127.0.0.1", Port: 9092}},
			Topics: []metadata.ResponseTopic{{Name: "t", Partitions: []metadata.ResponsePartition{
				{PartitionIndex: 0, LeaderID: 1, ReplicaNodes: []int32{1}, IsrNodes: []int32{1}},
			}}},
		}, nil
	case *produce.Request:
		for range 5000 {
			apply(&settings{Max: 1000})
		}
		records := req.Topics[0].Partitions[0].RecordSet.Records
		for {
			rec, err := records.ReadRecord()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, err
			}
			for _, h := range rec.Headers {
				b.headers[h.Key] = string(h.Value)
			}
		}
		return &produce.Response{Topics: []produce.ResponseTopic{{Topic: "t", Partitions: []produce.ResponsePartition{{}}}}}, nil
	}
	return nil, fmt.Errorf("unexpected request %T", req)
}
