// Package transport carries tm's streams between machines over tailcat: one
// tailcat server per shared namespace, and a tunnel per remote namespace a
// server connects to. tailcat promises no API stability, so this is the only
// package that imports it.
package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// port is the port a shared namespace listens on at its tailcat address. Any
// would do: the address alone picks the namespace.
const port = 7

// Keys is what keeps a shared namespace's address the same across restarts:
// the server's node key, the pre-shared key, and the relay region the address
// pins. It is a secret — the address is derived from it — so it is stored 0600.
type Keys struct {
	Node key.NodePrivate     `json:"node"`
	PSK  tailcat.PresharedKey `json:"psk"`
	// Region is the relay region chosen when the namespace was first shared
	// (nil until then). Passing it back on every later start gives the same
	// address without fetching the relay list.
	Region *tailcfg.DERPRegion `json:"region,omitempty"`
}

// NewKeys makes the keys for a newly shared — or rotated — namespace.
func NewKeys() *Keys {
	return &Keys{Node: key.NewNode(), PSK: tailcat.NewPresharedKey()}
}

// Logf is a printf-style logger.
type Logf func(format string, args ...any)

// Options configures tailcat for both ends.
type Options struct {
	// DERPMapURL is where the relay list is fetched from; empty uses tailcat's
	// default. Pointing it at a list of one's own relays runs tm without
	// Tailscale's public ones (and lets the tests run offline).
	DERPMapURL string
	// Logf receives tailcat's diagnostics, with the address redacted.
	Logf Logf
}

// logf wraps opt.Logf so it never writes secret, and drops tailcat's verbose
// debug lines.
func (opt Options) logf(secret string) func(string, ...any) {
	return func(format string, args ...any) {
		if opt.Logf == nil || strings.HasPrefix(format, "[v") {
			return
		}

		msg := strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf(format, args...), secret, "<address>"))
		opt.Logf("tailcat: %s", msg)
	}
}

// Share is one shared namespace's tailcat listener.
type Share struct {
	srv  *tailcat.Server
	ln   net.Listener
	addr string
}

// Listen brings up the tailcat server for keys and listens on it. When keys
// has no region yet, tailcat picks the nearest one, which is recorded in keys
// for the caller to save.
func Listen(ctx context.Context, keys *Keys, opt Options) (*Share, error) {
	srv := &tailcat.Server{
		Key:          keys.Node,
		PresharedKey: keys.PSK,
		Region:       keys.Region,
		DERPMapURL:   opt.DERPMapURL,
	}

	// The address isn't known before the server starts, so nothing is logged
	// until it is, and from then on it is redacted.
	var known atomic.Pointer[string]

	srv.Logf = func(format string, args ...any) {
		if a := known.Load(); a != nil {
			opt.logf(*a)(format, args...)
		}
	}

	ln, err := srv.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
	if err != nil {
		_ = srv.Close()

		return nil, err
	}

	addr := string(srv.TailcatAddr())
	known.Store(&addr)

	if keys.Region == nil {
		ci, err := tailcat.ParseAddr(tailcat.Addr(addr))
		if err == nil && len(ci.Region) > 0 {
			keys.Region = ci.Region[0]
		}
	}

	return &Share{srv: srv, ln: ln, addr: addr}, nil
}

// Addr is the namespace's tailcat address: the only credential needed to reach
// it.
func (s *Share) Addr() string { return s.addr }

// Accept waits for the next stream from a client.
func (s *Share) Accept() (net.Conn, error) { return s.ln.Accept() }

// StopAccepting stops taking new streams, leaving the open ones up until Close.
func (s *Share) StopAccepting() { _ = s.ln.Close() }

// Close stops listening and shuts the tailcat server down.
func (s *Share) Close() error {
	_ = s.ln.Close()

	return s.srv.Close()
}

// Stale reports whether the relay region keys pin is no longer in the relay
// list — or has moved — so the address may stop working and sharing again
// should pick a new one. An unreachable list says nothing, so it isn't stale.
func Stale(ctx context.Context, keys *Keys, opt Options) bool {
	if keys.Region == nil {
		return false
	}

	var opts []any
	if opt.DERPMapURL != "" {
		opts = append(opts, tailcat.DERPMapURL(opt.DERPMapURL))
	}

	dm, err := tailcat.FetchDERPMap(ctx, opts...)
	if err != nil || dm == nil {
		return false
	}

	cur := dm.Regions[keys.Region.RegionID]
	if cur == nil {
		return true
	}

	return !slices.Equal(nodeHosts(keys.Region), nodeHosts(cur))
}

// nodeHosts is what identifies a region's relays, for telling whether a pinned
// region has moved.
func nodeHosts(r *tailcfg.DERPRegion) []string {
	hosts := make([]string, 0, len(r.Nodes))
	for _, n := range r.Nodes {
		hosts = append(hosts, n.HostName+"|"+n.IPv4+"|"+n.IPv6+"|"+strconv.Itoa(n.DERPPort))
	}

	return hosts
}

// Tunnel reaches one remote namespace at its tailcat address.
type Tunnel struct {
	c *tailcat.Client
}

// ErrBadAddress is an address that isn't a tailcat address.
var ErrBadAddress = errors.New("not a tailcat address")

// CleanAddr strips what a copy and paste of an address can add — line breaks
// where a terminal wrapped it, spaces — and checks what is left is an address.
func CleanAddr(s string) (string, error) {
	addr := strings.Join(strings.Fields(s), "")

	if _, err := tailcat.ParseAddr(tailcat.Addr(addr)); err != nil {
		return "", ErrBadAddress
	}

	return addr, nil
}

// NewTunnel prepares a tunnel to the namespace at addr. It connects on first
// use.
func NewTunnel(addr string, opt Options) *Tunnel {
	c := tailcat.NewClient(tailcat.Addr(addr))
	c.DERPMapURL = opt.DERPMapURL
	c.Logf = opt.logf(addr)

	return &Tunnel{c: c}
}

// Dial opens a stream to the remote namespace's server.
func (t *Tunnel) Dial(ctx context.Context) (net.Conn, error) {
	return t.c.DialTCPPort(ctx, port)
}

// Ping registers with the remote server again — what a client must do once that
// server restarted, which forgets it — and reports the relay round trip.
func (t *Tunnel) Ping(ctx context.Context) (time.Duration, error) {
	r, err := t.c.Ping(ctx)

	return r.Latency, err
}

// Path reports how the tunnel reaches the remote server: "direct" once NAT
// traversal found a direct path, otherwise "relayed". Asking also nudges the
// tunnel towards a direct path.
func (t *Tunnel) Path(ctx context.Context) (string, error) {
	r, err := t.c.DiscoPing(ctx)
	if err != nil {
		return "", err
	}

	if r.Endpoint != "" {
		return "direct", nil
	}

	return "relayed", nil
}

// Close shuts the tunnel down.
func (t *Tunnel) Close() error { return t.c.Close() }
