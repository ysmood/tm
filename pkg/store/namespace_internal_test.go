package store

import (
	"testing"

	"github.com/ysmood/got"
)

func TestNormalizeHost(t *testing.T) {
	g := got.T(t)

	g.Eq(normalizeHost("Devbox.local"), "devbox")
	g.Eq(normalizeHost(" MyMac \n"), "mymac")
	g.Eq(normalizeHost("localhost"), "local")
	g.Eq(normalizeHost("localhost.localdomain"), "local")
	g.Eq(normalizeHost(""), "local")
	g.Eq(normalizeHost(".x"), "local")
}
