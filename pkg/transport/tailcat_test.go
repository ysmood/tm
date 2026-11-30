package transport_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ysmood/got"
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
	g.NotNil(keys.Region) // the region picked is recorded, to pin it from now on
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

	g.False(transport.Stale(ctx, &saved, opt))
}

// A tunnel to the address reaches the listener.
func TestTunnelReachesShare(t *testing.T) {
	g, ctx, opt := setup(t)

	share, err := transport.Listen(ctx, transport.NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })

	go func() {
		c, err := share.Accept()
		if err == nil {
			_, _ = io.Copy(c, c)
		}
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

	buf := make([]byte, 4)
	_, err = io.ReadFull(c, buf)
	g.E(err)
	g.Eq(string(buf), "meow")

	_, err = tun.Ping(ctx)
	g.E(err)

	_, err = transport.CleanAddr("not an address")
	g.Is(err, transport.ErrBadAddress)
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
