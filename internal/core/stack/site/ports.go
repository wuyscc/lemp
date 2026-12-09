package site

import (
	"net"
	"strconv"
	"strings"
)

const (
	DefaultHTTPPort  = 80
	DefaultHTTPSPort = 443
)

// Port defaults also allow older helper clients to omit the listener fields.
func Ports(http, https int) (int, int) {
	if http == 0 {
		http = DefaultHTTPPort
	}
	if https == 0 {
		https = DefaultHTTPSPort
	}
	return http, https
}

func PortError(http, https int) (field, reason string) {
	switch {
	case http < 1 || http > 65535:
		return "http_port", "must be between 1 and 65535"
	case https < 1 || https > 65535:
		return "https_port", "must be between 1 and 65535"
	case http == DefaultHTTPSPort:
		return "http_port", "port 443 is reserved for HTTPS"
	case https == DefaultHTTPPort:
		return "https_port", "port 80 is reserved for HTTP"
	case http == https:
		return "https_port", "must differ from the HTTP port"
	}
	return "", ""
}

func Origin(domain string, ssl bool, http, https int) string {
	http, https = Ports(http, https)
	if ssl {
		return "https://" + Authority(domain, https, DefaultHTTPSPort)
	}
	return "http://" + Authority(domain, http, DefaultHTTPPort)
}

func Authority(host string, port, defaultPort int) string {
	if port == defaultPort {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

type Listener struct {
	Port int
	TLS  bool
}

// Listeners reads HTTP listen directives from a vhost or an nginx config dump.
func Listeners(conf string) []Listener {
	var out []Listener
	var args []string
	var word strings.Builder
	var quote rune
	var escape, comment bool
	flush := func() {
		if word.Len() != 0 {
			args = append(args, word.String())
			word.Reset()
		}
	}
	for _, r := range conf {
		switch {
		case comment:
			comment = r != '\n'
		case escape:
			word.WriteRune(r)
			escape = false
		case r == '\\':
			escape = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '#':
			flush()
			comment = true
		case r == ';' || r == '{' || r == '}':
			flush()
			if r == ';' && len(args) > 1 && args[0] == "listen" {
				if l, ok := parseListener(args[1:]); ok {
					out = append(out, l)
				}
			}
			args = args[:0]
		case r == ' ' || r == '\r' || r == '\n' || r == '\t':
			flush()
		default:
			word.WriteRune(r)
		}
	}
	return out
}

func parseListener(args []string) (Listener, bool) {
	address := args[0]
	if strings.HasPrefix(address, "unix:") {
		return Listener{}, false
	}
	port, err := strconv.Atoi(address)
	if err != nil {
		if _, p, splitErr := net.SplitHostPort(address); splitErr == nil {
			port, err = strconv.Atoi(p)
		} else {
			port, err = DefaultHTTPPort, nil
		}
	}
	l := Listener{Port: port}
	for _, opt := range args[1:] {
		switch opt {
		case "udp", "quic":
			return Listener{}, false
		case "ssl":
			l.TLS = true
		}
	}
	return l, err == nil && port > 0 && port <= 65535
}

// VhostPorts accepts one HTTP and one HTTPS application port. A port-80
// challenge listener may coexist with a single custom HTTP listener.
func VhostPorts(listeners []Listener) (http, https int, ambiguous bool) {
	for _, l := range listeners {
		if l.TLS {
			ambiguous = ambiguous || https != 0 && https != l.Port
			https = l.Port
		} else if l.Port != DefaultHTTPPort {
			ambiguous = ambiguous || http != 0 && http != l.Port
			http = l.Port
		}
	}
	http, https = Ports(http, https)
	field, _ := PortError(http, https)
	return http, https, ambiguous || field != ""
}
