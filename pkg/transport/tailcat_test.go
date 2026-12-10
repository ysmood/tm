package transport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/proto"
	"github.com/ysmood/tm/pkg/transport"
	"github.com/ysmood/tm/pkg/transport/transporttest"
)

func setup(t *testing.T) (got.G, context.Context, transport.Options) {
	g := got.T(t)
	g.PanicAfter(time.Minute)

	return g, g.Context(), transport.Options{DERPMapURL: transporttest.Relay(t)}
}

// A namespace shared with saved keys gets the same address on every start, so
// the address handed out survives a server restart; fresh keys give a new one.
func TestSavedKeysKeepTheAddress(t *testing.T) {
	g, ctx, opt := setup(t)

	keys := transport.NewKeys()

	first, err := transport.Listen(ctx, keys, opt)
	g.E(err)
	g.Neq(keys.Region, 0) // the region picked is recorded, for the address to keep
	g.Eq(transport.Addr(keys), first.Addr())
	g.E(first.Close())

	// What is saved to disk, and read back.
	data, err := json.Marshal(keys)
	g.E(err)

	var saved transport.Keys
	g.E(json.Unmarshal(data, &saved))

	second, err := transport.Listen(ctx, &saved, opt)
	g.E(err)
	g.Cleanup(func() { _ = second.Close() })
	g.Eq(second.Addr(), first.Addr())

	other, err := transport.Listen(ctx, transport.NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = other.Close() })
	g.Neq(other.Addr(), first.Addr())
}

// The address names its relay region by number, so it is short; and a region
// that left the relay list is replaced, since no address can reach it.
func TestAddressNamesTheRegion(t *testing.T) {
	g, ctx, opt := setup(t)

	keys := transport.NewKeys()
	keys.Region = 999 // no such region

	share, err := transport.Listen(ctx, keys, opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })
	g.Neq(keys.Region, 999)

	ci, err := tailcat.ParseAddr(tailcat.Addr(share.Addr()))
	g.E(err)
	g.Eq(ci.RegionID, keys.Region)
	g.Len(ci.Region, 0)
	g.Lt(len(share.Addr()), 160)
}

// A tunnel to the address reaches the listener, and each stream says which
// machine it is from.
func TestTunnelReachesShare(t *testing.T) {
	g, ctx, opt := setup(t)

	share, err := transport.Listen(ctx, transport.NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })

	opt.Identity = transport.NewIdentity()
	from := make(chan string, 1)

	go func() {
		c, err := share.Accept()
		if err != nil {
			return
		}

		machine, err := share.Identify(c)
		if err != nil {
			machine = err.Error()
		}

		from <- machine

		_, _ = io.Copy(c, c)
	}()

	// A pasted address may have been wrapped by the terminal it was copied from.
	addr, err := transport.CleanAddr(share.Addr()[:20] + "\n  " + share.Addr()[20:])
	g.E(err)
	g.Eq(addr, share.Addr())

	tun := transport.NewTunnel(addr, opt)

	g.Cleanup(func() { _ = tun.Close() })

	c, err := tun.Dial(ctx)
	g.E(err)

	_, err = c.Write([]byte("meow"))
	g.E(err)

	g.Eq(<-from, opt.Identity.Public())

	buf := make([]byte, 4)
	_, err = io.ReadFull(c, buf)
	g.E(err)
	g.Eq(string(buf), "meow")

	_, err = tun.Ping(ctx)
	g.E(err)

	_, err = transport.CleanAddr("not an address")
	g.Is(err, transport.ErrBadAddress)
}

// A stream through a tunnel compresses once its two ends have shaken hands,
// and carries frames of any size both ways.
func TestTunnelStreamCompresses(t *testing.T) {
	g, ctx, opt := setup(t)

	share, err := transport.Listen(ctx, transport.NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })

	type compressor interface {
		CompressWrites(bulk bool) error
		CompressReads() error
	}

	accepted := make(chan bool, 1)

	go func() {
		nc, err := share.Accept()
		if err != nil {
			return
		}

		if _, err := share.Identify(nc); err != nil {
			return
		}

		_, ok := nc.(compressor)
		accepted <- ok

		c := proto.NewConn(nc)

		if _, err := proto.Accept(c, proto.Version, "devbox"); err != nil {
			return
		}

		for {
			mt, p, err := c.Read()
			if err != nil {
				return
			}

			_ = c.Write(mt, p)
		}
	}()

	tun := transport.NewTunnel(share.Addr(), opt)

	g.Cleanup(func() { _ = tun.Close() })

	nc, err := tun.Dial(ctx)
	g.E(err)

	_, ok := nc.(compressor)
	g.True(ok)

	c := proto.NewConn(nc)

	g.Cleanup(func() { _ = c.Close() })

	w, err := proto.Open(c, proto.Hello{Proto: proto.Version, Kind: proto.KindAttach}, "server")
	g.E(err)
	g.Eq(w.Host, "devbox")
	g.True(<-accepted)

	line := []byte("\x1b[32mok\x1b[0m  \tgithub.com/ysmood/tm/pkg/worker\t0.41s\r\n")

	for _, payload := range [][]byte{[]byte("a"), line, bytes.Repeat(line, 8000), nil} {
		g.E(c.Write(proto.MsgOutput, payload))

		mt, p, err := c.Read()
		g.E(err)
		g.Eq(mt, proto.MsgOutput)
		g.True(bytes.Equal(p, payload))
	}
}

// tailcat's diagnostics never carry the address.
func TestLogsRedactTheAddress(t *testing.T) {
	g, ctx, opt := setup(t)

	var logs strings.Builder

	var mu sync.Mutex

	opt.Logf = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()

		fmt.Fprintf(&logs, format+"\n", args...)
	}

	share, err := transport.Listen(ctx, transport.NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })

	tun := transport.NewTunnel(share.Addr(), opt)

	g.Cleanup(func() { _ = tun.Close() })

	_, _ = tun.Ping(ctx)

	mu.Lock()
	defer mu.Unlock()

	g.Gt(logs.Len(), 0)
	g.False(strings.Contains(logs.String(), share.Addr()))
}
