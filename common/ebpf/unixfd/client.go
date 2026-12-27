package unixfd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/cilium/ebpf"
	"go.uber.org/zap"
	"golang.org/x/sys/unix"
)

// The kernel's limit for one message (SCM_MAX_FD).
const maxFDs = 253

// Shortened in tests.
var retryInterval = 2 * time.Second

// Client gets the maps and updates of one of the server's endpoints, and reconnects when the server restarts.
type Client struct {
	SocketPath string
	Logger     *zap.Logger
	Request    string

	// OnConnect gets the endpoint's maps and has to close them.
	OnConnect func(maps []*ebpf.Map)
	// OnNewLine gets each update the server writes. Optional.
	OnNewLine func(update string)
	// OnDisconnect follows each OnConnect once the connection is lost. Optional.
	OnDisconnect func()
}

// Run returns after ctx is canceled. It makes all the callbacks itself, one at a time.
func (c *Client) Run(ctx context.Context) {
	var lastServerStart time.Time
	var lastErr string

	for {
		// The server creates the socket file when it starts, so a new file means a new server.
		socket, err := os.Stat(c.SocketPath)
		isNewServer := err == nil && !socket.ModTime().Equal(lastServerStart)

		// One connection per server is enough to get its maps, and older servers close it right after that.
		// Only clients that also want new lines connect to the same server again.
		if err == nil && (isNewServer || c.OnNewLine != nil) {
			var conn *net.UnixConn
			var maps []*ebpf.Map
			connCtx, disconnect := context.WithCancel(ctx)
			conn, err = c.connect(connCtx)
			if err == nil {
				maps, err = receiveMaps(conn)
			}
			if err == nil {
				lastServerStart = socket.ModTime()
				c.OnConnect(maps)
				err = c.readLines(conn)
				if c.OnDisconnect != nil {
					c.OnDisconnect()
				}
			}
			disconnect()
		}

		if err != nil && err.Error() != lastErr && ctx.Err() == nil {
			c.Logger.Info("no connection to the eBPF map server, retrying", zap.String("request", c.Request), zap.Error(err))
		}
		lastErr = fmt.Sprint(err)

		select {
		case <-ctx.Done():
			return
		case <-time.After(retryInterval):
		}
	}
}

// connect sends the request. Canceling ctx closes the connection.
func (c *Client) connect(ctx context.Context) (*net.UnixConn, error) {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: c.SocketPath, Net: "unix"})
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { _ = conn.Close() })

	if _, err := conn.Write([]byte(c.Request)); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	return conn, nil
}

// readLines returns when the connection is lost, without an error if the server closed it.
func (c *Client) readLines(conn *net.UnixConn) error {
	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		if c.OnNewLine != nil {
			c.OnNewLine(lines.Text())
		}
	}
	return lines.Err()
}

func receiveMaps(conn *net.UnixConn) ([]*ebpf.Map, error) {
	// The response ends with a newline if there are no maps.
	response := make([]byte, len(respOK+"\n"))
	oob := make([]byte, unix.CmsgSpace(4*maxFDs))
	n, oobn, _, _, err := conn.ReadMsgUnix(response, oob)
	if err != nil {
		return nil, fmt.Errorf("request not served: %w", err)
	}
	if strings.TrimSpace(string(response[:n])) != respOK {
		return nil, fmt.Errorf("unexpected response %q", response[:n])
	}
	fds, err := parseFDs(oob[:oobn])
	if err != nil {
		return nil, fmt.Errorf("parse FDs: %w", err)
	}

	var maps []*ebpf.Map
	for _, fd := range fds {
		// Closes fd on failure.
		m, mapErr := ebpf.NewMapFromFD(fd)
		if mapErr != nil {
			err = errors.Join(err, mapErr)
			continue
		}
		maps = append(maps, m)
	}
	if err != nil {
		for _, m := range maps {
			_ = m.Close()
		}
		return nil, err
	}
	return maps, nil
}

func parseFDs(oob []byte) ([]int, error) {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	return unix.ParseUnixRights(&msgs[0])
}
