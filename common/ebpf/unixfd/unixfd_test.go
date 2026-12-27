package unixfd

import (
	"context"
	"io"
	"net"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	testTimeout = 5 * time.Second
	// Relative, since a temporary folder's path can exceed the length limit of a unix socket path.
	testSocket = "s.sock"
)

func init() {
	retryInterval = 10 * time.Millisecond
}

func TestClient(t *testing.T) {
	t.Run("receives", func(t *testing.T) {
		t.Run("maps in the endpoint's order", func(t *testing.T) {
			t.Chdir(t.TempDir())
			startServer(t, map[string]Endpoint{ReqGetLogsFD: {Maps: []*ebpf.Map{newMap(t, 4), newMap(t, 8)}}})

			valueSizes := make(chan uint32, 2)
			startClient(t, &Client{Request: ReqGetLogsFD, OnConnect: func(maps []*ebpf.Map) {
				for _, m := range maps {
					valueSizes <- m.ValueSize()
					_ = m.Close()
				}
			}})
			require.EqualValues(t, 4, receive(t, valueSizes))
			require.EqualValues(t, 8, receive(t, valueSizes))
		})

		t.Run("lines from each new server", func(t *testing.T) {
			t.Chdir(t.TempDir())
			events := make(chan string, 10)
			startClient(t, &Client{
				Request:      ReqGetProfilesAttr,
				OnConnect:    func([]*ebpf.Map) { events <- "connected" },
				OnNewLine:    func(line string) { events <- line },
				OnDisconnect: func() { events <- "disconnected" },
			})
			for _, line := range []string{"R1:first", "R1:second"} {
				lines := make(chan string, 1)
				lines <- line
				stop := startServer(t, map[string]Endpoint{
					ReqGetProfilesAttr: {Subscribe: func() <-chan string { return lines }},
				})
				require.Equal(t, "connected", receive(t, events))
				require.Equal(t, line, receive(t, events))
				stop()
				require.Equal(t, "disconnected", receive(t, events))
			}
		})
	})

	t.Run("after the server closed the connection", func(t *testing.T) {
		tests := []struct {
			name                 string
			onNewLine            func(string)
			reconnectsSameServer bool
		}{
			{name: "reconnects if it wants lines", onNewLine: func(string) {}, reconnectsSameServer: true},
			{name: "waits for a new server if it only wants maps", onNewLine: nil, reconnectsSameServer: false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Chdir(t.TempDir())
				startClient(t, &Client{
					Request:   ReqGetTracesFD,
					OnConnect: func([]*ebpf.Map) {},
					OnNewLine: tt.onNewLine,
				})
				for range 2 {
					var connections atomic.Int32
					stop := startServer(t, map[string]Endpoint{ReqGetTracesFD: {Subscribe: func() <-chan string {
						connections.Add(1)
						return closedChannel()
					}}})
					require.Eventually(t, func() bool { return connections.Load() > 0 }, testTimeout, retryInterval)
					time.Sleep(10 * retryInterval)
					require.Equal(t, tt.reconnectsSameServer, connections.Load() > 1)
					stop()
				}
			})
		}
	})

	t.Run("logs each outage once", func(t *testing.T) {
		t.Chdir(t.TempDir())
		core, logs := observer.New(zap.InfoLevel)
		connected := make(chan struct{}, 10)
		startClient(t, &Client{
			Logger:    zap.New(core),
			Request:   ReqGetTracesFD,
			OnConnect: func([]*ebpf.Map) { connected <- struct{}{} },
		})
		time.Sleep(10 * retryInterval)
		require.Equal(t, 1, logs.Len())

		stop := startServer(t, map[string]Endpoint{ReqGetTracesFD: {}})
		receive(t, connected)
		before := logs.Len()
		stop()
		time.Sleep(10 * retryInterval)
		require.Equal(t, before+1, logs.Len())
	})
}

func TestServer(t *testing.T) {
	t.Run("answers", func(t *testing.T) {
		tests := []struct {
			name    string
			request string
			// The exact bytes, as released clients rely on them.
			want string
		}{
			{name: "with one line per update", request: ReqGetProfilesAttr, want: "OK\nR1:a\nU1\n"},
			{name: "nothing if there is no such endpoint", request: ReqGetLogsFD, want: ""},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Chdir(t.TempDir())
				updates := make(chan string, 2)
				updates <- "R1:a"
				updates <- "U1"
				close(updates)
				startServer(t, map[string]Endpoint{
					ReqGetProfilesAttr: {Subscribe: func() <-chan string { return updates }},
				})
				response, err := io.ReadAll(dial(t, tt.request))
				require.NoError(t, err)
				require.Equal(t, tt.want, string(response))
			})
		}
	})

	t.Run("keeps nothing for clients that left", func(t *testing.T) {
		t.Chdir(t.TempDir())
		startServer(t, map[string]Endpoint{ReqGetProfilesAttr: {}})
		before := runtime.NumGoroutine()
		for range 50 {
			conn := dial(t, ReqGetProfilesAttr)
			_, err := conn.Read(make([]byte, len(respOK+"\n")))
			require.NoError(t, err)
			require.NoError(t, conn.Close())
		}
		// Eventually uses a few goroutines itself.
		require.Eventually(t, func() bool { return runtime.NumGoroutine() < before+10 }, testTimeout, retryInterval)
	})

	t.Run("stops while a client", func(t *testing.T) {
		t.Run("hasn't sent its request", func(t *testing.T) {
			t.Chdir(t.TempDir())
			stop := startServer(t, nil)
			dial(t, "")
			time.Sleep(10 * retryInterval)
			stop()
		})

		t.Run("doesn't read", func(t *testing.T) {
			t.Chdir(t.TempDir())
			updates := make(chan string)
			stop := startServer(t, map[string]Endpoint{
				ReqGetProfilesAttr: {Subscribe: func() <-chan string { return updates }},
			})
			dial(t, ReqGetProfilesAttr)
			// Fill the socket until the server is blocked in a write.
			update := strings.Repeat("a", 1<<20)
			for blocked := false; !blocked; {
				select {
				case updates <- update:
				case <-time.After(10 * retryInterval):
					blocked = true
				}
			}
			stop()
		})
	})
}

// startServer returns a function that stops the server and waits for it.
func startServer(t *testing.T, endpoints map[string]Endpoint) (stop func()) {
	server := &Server{SocketPath: testSocket, Logger: logr.Discard(), Endpoints: endpoints}
	return start(t, func(ctx context.Context) { _ = server.Run(ctx) })
}

func startClient(t *testing.T, client *Client) {
	client.SocketPath = testSocket
	if client.Logger == nil {
		client.Logger = zap.NewNop()
	}
	start(t, client.Run)
}

// start calls run in the background until stop is called or the test ends.
func start(t *testing.T, run func(ctx context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	stop = func() {
		cancel()
		receive(t, done)
	}
	t.Cleanup(stop)
	return stop
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	var value T
	select {
	case value = <-ch:
	case <-time.After(testTimeout):
		require.Fail(t, "timed out")
	}
	return value
}

// dial sends a request to the server without using the client.
func dial(t *testing.T, request string) *net.UnixConn {
	var conn *net.UnixConn
	require.Eventually(t, func() bool {
		var err error
		conn, err = net.DialUnix("unix", nil, &net.UnixAddr{Name: testSocket, Net: "unix"})
		return err == nil
	}, testTimeout, time.Millisecond)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(testTimeout)))
	_, err := conn.Write([]byte(request))
	require.NoError(t, err)
	return conn
}

func closedChannel() <-chan string {
	ch := make(chan string)
	close(ch)
	return ch
}

func newMap(t *testing.T, valueSize uint32) *ebpf.Map {
	m, err := ebpf.NewMap(&ebpf.MapSpec{Type: ebpf.Array, KeySize: 4, ValueSize: valueSize, MaxEntries: 1})
	if err != nil {
		t.Skip("creating eBPF maps needs Linux and CAP_BPF:", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}
