// Package transport carries tm's streams between machines over tailcat: one
// tailcat server per shared namespace, and a tunnel per remote namespace a
// server connects to. tailcat promises no API stability, so this is the only
// package that imports it.
package transport

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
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
// names. It is a secret — the address is derived from it — so it is stored 0600.
type Keys struct {
	Node key.NodePrivate      `json:"node"`
	PSK  tailcat.PresharedKey `json:"psk"`
	// Region is the number of the relay region picked when the namespace was
	// first shared (0 until then). The address names the region by this number,
	// which both ends look up in the relay list, so it stays short and keeps
	// working when the region's relays move.
	Region tailcfg.DERPRegionID `json:"region,omitempty"`
}

// NewKeys makes the keys for a newly shared — or rotated — namespace.
func NewKeys() *Keys {
	return &Keys{Node: key.NewNode(), PSK: tailcat.NewPresharedKey()}
}

// Identity is the key a machine proves who it is with, on each stream it opens
// to a namespace shared elsewhere: the namespace's server lets machines in by
// the public half. It is a secret, so it is stored 0600.
type Identity struct {
	Key ed25519.PrivateKey `json:"key"`
}

// NewIdentity makes an identity.
func NewIdentity() *Identity {
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		panic(err)
	}

	return &Identity{Key: priv}
}

// Public is the public half of the identity, as Share.Identify reports it.
func (id *Identity) Public() string {
	pub, _ := id.Key.Public().(ed25519.PublicKey)

	return base64.RawURLEncoding.EncodeToString(pub)
}

// proofContext is signed along with a tunnel's key, so a proof is good for
// nothing else.
const proofContext = "tm: stream from the machine with this tailcat key\x00"

// proofSize is the length of the proof a tunnel opens each stream with: the
// public key, then the signature.
const proofSize = ed25519.PublicKeySize + ed25519.SignatureSize

// proof is what a tunnel connecting with tailcat key node opens each stream
// with, to prove it is id's: id's public key, and its signature of node. The
// tunnel's key is new for each tunnel and only its holder can send from it, so
// whoever sees a proof can't use it.
func (id *Identity) proof(node key.NodePublic) []byte {
	pub, _ := id.Key.Public().(ed25519.PublicKey)

	return append(pub, ed25519.Sign(id.Key, node.AppendTo([]byte(proofContext)))...)
}

// ErrNoProof is a stream that didn't open with a valid proof of who sent it.
var ErrNoProof = errors.New("the stream carries no valid proof of its machine")

// proofTimeout bounds the wait for a stream's proof.
const proofTimeout = 10 * time.Second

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
	// Identity is who a tunnel's streams say they are from. Nil, each tunnel
	// makes up its own, which no server has let in before.
	Identity *Identity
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
// has no region yet, or its region left the relay list, the nearest one is
// picked and recorded in keys for the caller to save.
func Listen(ctx context.Context, keys *Keys, opt Options) (*Share, error) {
	region, err := pickRegion(ctx, keys, opt)
	if err != nil {
		return nil, err
	}

	addr := Addr(keys)

	srv := &tailcat.Server{
		Key:          keys.Node,
		PresharedKey: keys.PSK,
		Region:       region,
		DERPMapURL:   opt.DERPMapURL,
		Logf:         opt.logf(addr),
	}

	ln, err := srv.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
	if err != nil {
		_ = srv.Close()

		return nil, err
	}

	return &Share{srv: srv, ln: ln, addr: addr}, nil
}

// pickRegion returns the relay region keys names, picking the nearest one
// first when it names none — or one the relay list no longer has, which no
// address can reach.
func pickRegion(ctx context.Context, keys *Keys, opt Options) (*tailcfg.DERPRegion, error) {
	fetch := []any{tailcat.ExpandForServer}
	if opt.DERPMapURL != "" {
		fetch = append(fetch, tailcat.DERPMapURL(opt.DERPMapURL))
	}

	dm, err := tailcat.FetchDERPMap(ctx, fetch...)
	if err != nil {
		return nil, err
	}

	ci := tailcat.ConnInfo{RegionID: keys.Region}
	if keys.Region == 0 || dm.Regions[keys.Region] == nil {
		ci.RegionID = -1 // the nearest
	}

	if err := ci.Expand(ctx, tailcat.ExpandForServer, dm); err != nil {
		return nil, err
	}

	keys.Region = ci.Region[0].RegionID

	return ci.Region[0], nil
}

// Addr is the address of the namespace shared with keys, which must name a
// region: the server's keys, the pre-shared key, and the region's number.
func Addr(keys *Keys) string {
	ci := tailcat.ConnInfo{
		ServerPublic:      tailcat.NodePublic{NodePublic: keys.Node.Public()},
		ServerDiscoPublic: tailcat.DiscoPublicForNode(keys.Node),
		PresharedKey:      keys.PSK,
		RegionID:          keys.Region,
	}

	return string(ci.Addr())
}

// Addr is the namespace's tailcat address, which a machine needs to reach it
// (and to be let in).
func (s *Share) Addr() string { return s.addr }

// Accept waits for the next stream from a client.
func (s *Share) Accept() (net.Conn, error) {
	nc, err := s.ln.Accept()
	if err != nil {
		return nil, err
	}

	return newStream(nc), nil
}

// Identify reads the proof a stream Accept returned opens with, and returns
// the public key of the machine that sent it — checked against the tailcat key
// the stream came from, which the tunnel authenticated.
func (s *Share) Identify(nc net.Conn) (string, error) {
	node, ok := s.srv.PeerKey(nc.RemoteAddr())
	if !ok {
		return "", ErrNoProof
	}

	_ = nc.SetReadDeadline(time.Now().Add(proofTimeout))

	p := make([]byte, proofSize)
	if _, err := io.ReadFull(nc, p); err != nil {
		return "", err
	}

	_ = nc.SetReadDeadline(time.Time{})

	pub := ed25519.PublicKey(p[:ed25519.PublicKeySize])

	if !ed25519.Verify(pub, node.AppendTo([]byte(proofContext)), p[ed25519.PublicKeySize:]) {
		return "", ErrNoProof
	}

	return base64.RawURLEncoding.EncodeToString(pub), nil
}

// StopAccepting stops taking new streams, leaving the open ones up until Close.
func (s *Share) StopAccepting() { _ = s.ln.Close() }

// Close stops listening and shuts the tailcat server down.
func (s *Share) Close() error {
	_ = s.ln.Close()

	return s.srv.Close()
}

// Tunnel reaches one remote namespace at its tailcat address.
type Tunnel struct {
	c     *tailcat.Client
	proof []byte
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

// NewTunnel prepares a tunnel to the namespace at addr, whose streams say they
// are opt.Identity's. It connects on first use.
func NewTunnel(addr string, opt Options) *Tunnel {
	id := opt.Identity
	if id == nil {
		id = NewIdentity()
	}

	// A new tailcat key for each tunnel: the server knows nothing of it, so it
	// is quick to connect, and no two tunnels share one at the relay.
	node := key.NewNode()

	c := tailcat.NewClient(tailcat.Addr(addr))
	c.Key = node
	c.DERPMapURL = opt.DERPMapURL
	c.Logf = opt.logf(addr)

	return &Tunnel{c: c, proof: id.proof(node.Public())}
}

// Dial opens a stream to the remote namespace's server, opening it with the
// proof of who it is from.
func (t *Tunnel) Dial(ctx context.Context) (net.Conn, error) {
	nc, err := t.c.DialTCPPort(ctx, port)
	if err != nil {
		return nil, err
	}

	if d, ok := ctx.Deadline(); ok {
		_ = nc.SetWriteDeadline(d)
	}

	if _, err := nc.Write(t.proof); err != nil {
		_ = nc.Close()

		return nil, err
	}

	_ = nc.SetWriteDeadline(time.Time{})

	return newStream(nc), nil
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
