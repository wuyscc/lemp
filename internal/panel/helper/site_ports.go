package helper

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) checkSiteListeners(ctx context.Context, a rpc.VhostArgs) error {
	http, https := site.Ports(a.HTTPPort, a.HTTPSPort)
	if http == site.DefaultHTTPPort && (!a.SSL || https == site.DefaultHTTPSPort) {
		return nil
	}
	res, err := s.run(ctx, rpc.CodeNginxTestFailed, "nginx", "-T")
	s.fixNginxLabels(ctx)
	if err != nil {
		return err
	}
	listeners := site.Listeners(string(res))
	if http != site.DefaultHTTPPort {
		if err := s.checkSitePort(listeners, "http_port", http, false); err != nil {
			return err
		}
	}
	if a.SSL && https != site.DefaultHTTPSPort {
		return s.checkSitePort(listeners, "https_port", https, true)
	}
	return nil
}

func (s *Server) checkSitePort(listeners []site.Listener, field string, port int, tls bool) error {
	inNginx := false
	for _, listener := range listeners {
		if listener.Port != port {
			continue
		}
		if listener.TLS != tls {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("port %d already uses the other protocol in Nginx", port)}
		}
		inNginx = true
	}
	if inNginx || s.cfg.Root != "" {
		return nil
	}
	p := strconv.Itoa(port)
	if err := checkTCPBind("tcp4", net.JoinHostPort("0.0.0.0", p)); err != nil {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("Nginx cannot bind TCP port %d. Check for another service using it", port)}
	}
	if nginx.HasIPv6() {
		if err := checkTCPBind("tcp6", net.JoinHostPort("::", p)); err != nil {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("Nginx cannot bind IPv6 TCP port %d. Check for another service using it", port)}
		}
	}
	return nil
}

func checkTCPBind(network, address string) error {
	l, err := net.Listen(network, address)
	if err != nil {
		return err
	}
	return l.Close()
}

// systemctl reload reports that nginx accepted the signal. Check that the
// master actually opened the custom sockets before committing the change.
func (s *Server) verifySitePorts(a rpc.VhostArgs) func(context.Context) error {
	http, https := site.Ports(a.HTTPPort, a.HTTPSPort)
	if s.cfg.Root != "" || http == site.DefaultHTTPPort && (!a.SSL || https == site.DefaultHTTPSPort) {
		return nil
	}
	return func(ctx context.Context) error {
		if http != site.DefaultHTTPPort {
			if err := waitForSitePort(ctx, "http_port", http); err != nil {
				return err
			}
		}
		if a.SSL && https != site.DefaultHTTPSPort {
			return waitForSitePort(ctx, "https_port", https)
		}
		return nil
	}
}

func waitForSitePort(ctx context.Context, field string, port int) error {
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
