package helper

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"meow/internal/panel/helper/rpc"
)

// portProbe abstracts host TCP bind and listener readiness checks for custom
// site ports so tests can inject fake probes or use a no-op probe under Root.
type portProbe interface {
	checkBind(network, address string) error
	waitOpen(ctx context.Context, field string, port int) error
}

func defaultPortProbe(root string) portProbe {
	if root != "" {
		return noopPortProbe{}
	}
	return netPortProbe{}
}

type noopPortProbe struct{}

func (noopPortProbe) checkBind(string, string) error { return nil }

func (noopPortProbe) waitOpen(context.Context, string, int) error { return nil }

type netPortProbe struct{}

func (netPortProbe) checkBind(network, address string) error {
	l, err := net.Listen(network, address)
	if err != nil {
		return err
	}
	return l.Close()
}

func (netPortProbe) waitOpen(ctx context.Context, field string, port int) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		conn, err := dialer.DialContext(ctx, "tcp4", address)
		if err == nil {
			conn.Close()
			return nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("Nginx did not open port %d. Check Nginx logs and SELinux port labels", port)}
		}
	}
}
