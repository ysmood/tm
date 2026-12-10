package proto

// The frame codec is unexported (Conn is the package's API), so its tests live
// inside the package.

import (
	"bytes"
	"testing"

	"github.com/ysmood/got"
)

func TestFrameRoundTrip(t *testing.T) {
	g := got.T(t)

	check := func(mt MsgType, payload []byte) {
		g.Helper()

		var buf bytes.Buffer

		g.E(writeFrame(&buf, mt, payload))
		gotType, gotPayload, err := readFrame(&buf)
		g.E(err)
		g.Eq(gotType, mt)
		g.Eq(gotPayload, payload)
	}

	check(MsgInput, []byte("hello"))
	check(MsgDetach, nil)
	check(MsgOutput, bytes.Repeat([]byte("x"), 70000)) // spans several reads
}

// A payload past MaxPayload is refused rather than written, so a corrupt length
// prefix can never be produced by this side.
func TestWriteFrameRejectsOversize(t *testing.T) {
	g := got.T(t)

	var buf bytes.Buffer

	g.Err(writeFrame(&buf, MsgOutput, make([]byte, MaxPayload+1)))
}

// writes records each write made to it.
type writes struct {
	bytes.Buffer

	sizes []int
}

func (w *writes) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))

	return w.Buffer.Write(p)
}

func (w *writes) Close() error { return nil }

// A frame of terminal output goes out as one write, header and payload
// together; only a larger one is split, and both read back the same.
func TestFrameIsOneWrite(t *testing.T) {
	g := got.T(t)

	w := &writes{}
	c := NewConn(w)

	small := bytes.Repeat([]byte("x"), maxOneWrite)
	large := bytes.Repeat([]byte("y"), maxOneWrite+1)

	g.E(c.Write(MsgOutput, small))
	g.E(c.Write(MsgDetach, nil))
	g.E(c.Write(MsgOutput, large))
	g.Eq(w.sizes, []int{5 + len(small), 5, 5, len(large)})

	for _, want := range [][]byte{small, nil, large} {
		_, p, err := c.Read()
		g.E(err)
		g.True(bytes.Equal(p, want))
	}
}
