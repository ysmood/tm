package transport

import (
	"testing"
	"time"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/transport/transporttest"
	"tailscale.com/types/key"
)

// A proof is good only on the tunnel it was made for: one seen on another
// tunnel, replayed, is refused.
func TestProofIsBoundToItsTunnel(t *testing.T) {
	g := got.T(t)
	g.PanicAfter(time.Minute)

	opt := Options{DERPMapURL: transporttest.Relay(t)}

	share, err := Listen(g.Context(), NewKeys(), opt)
	g.E(err)
	g.Cleanup(func() { _ = share.Close() })

	errs := make(chan error, 1)

	go func() {
		c, err := share.Accept()
		if err == nil {
			_, err = share.Identify(c)
		}

		errs <- err
	}()

	tun := NewTunnel(share.Addr(), opt)

	g.Cleanup(func() { _ = tun.Close() })

	tun.proof = NewIdentity().proof(key.NewNode().Public())

	_, err = tun.Dial(g.Context())
	g.E(err)
	g.Is(<-errs, ErrNoProof)
}
