package unixfd

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/go-logr/logr"
	"golang.org/x/sys/unix"

	commonlogger "github.com/odigos-io/odigos/common/logger"
)

// Server answers each client with the endpoint it asks for, and keeps the connection open so the
// client notices when the server goes away.
type Server struct {
	SocketPath string
	Logger     logr.Logger
	Endpoints  map[string]Endpoint
}

type Endpoint struct {
	// Maps are sent to the client in this order. They can't be nil.
	Maps []*ebpf.Map
	// Subscribe is called for each client and returns the updates to write to its socket, one per line. Optional.
	Subscribe func() <-chan string
}

// Run returns after ctx is canceled and all connections are closed, so the maps can be closed then.
func (s *Server) Run(ctx context.Context) error {
	logger := commonlogger.WrapLogr(s.Logger).WithName("unixfd")

	// A killed process leaves its socket file behind.
	_ = os.Remove(s.SocketPath)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.SocketPath, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.SocketPath, err)
	}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	logger.Info("unixfd server started", "socket", s.SocketPath)

	var connections sync.WaitGroup
	defer connections.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.Error(err, "accept failed")
			select {
			case <-ctx.Done():
			case <-time.After(retryInterval):
			}
			continue
		}
		connections.Go(func() {
			if err := s.serve(ctx, conn); err != nil {
				logger.V(1).Info("connection ended", "error", err)
			}
		})
	}
}

func (s *Server) serve(ctx context.Context, conn *net.UnixConn) error {
	// Canceled when the server stops, the client leaves or serve returns. Each of them closes conn.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(ctx, func() { _ = conn.Close() })

	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	request := string(buf[:n])
	endpoint, ok := s.Endpoints[request]
	if !ok {
		return fmt.Errorf("no endpoint for %q", request)
	}
	if err := sendMaps(conn, endpoint.Maps); err != nil {
		return fmt.Errorf("answer %s: %w", request, err)
	}

	go func() {
		// Clients send nothing after the request, so this returns when the client leaves. Otherwise
		// that is only noticed when writing the next update, and some endpoints have none.
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	var updates <-chan string
	if endpoint.Subscribe != nil {
		updates = endpoint.Subscribe()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case update, ok := <-updates:
			if !ok {
				return nil
			}
			// Write everything queued at once, so a new client gets the current state together.
			for range len(updates) {
				update += "\n" + <-updates
			}
			if _, err := conn.Write([]byte(update + "\n")); err != nil {
				return fmt.Errorf("write update: %w", err)
			}
		}
	}
}

func sendMaps(conn *net.UnixConn, maps []*ebpf.Map) error {
	if len(maps) == 0 {
		// Without maps, clients read the response as a line.
		_, err := conn.Write([]byte(respOK + "\n"))
		return err
	}
	fds := make([]int, 0, len(maps))
	for _, m := range maps {
		fds = append(fds, m.FD())
	}
	_, _, err := conn.WriteMsgUnix([]byte(respOK), unix.UnixRights(fds...), nil)
	return err
}
