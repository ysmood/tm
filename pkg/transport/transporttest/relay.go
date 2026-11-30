// Package transporttest runs what tm's tailcat transport needs, locally, so
// tests that share and connect namespaces need no internet.
package transporttest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tailscale.com/tstest/integration"
)

// Relay starts a localhost relay (DERP and STUN) and an HTTP server serving the
// relay list that names it, all stopped when tb ends. It returns the list's
// URL, which tm takes as TM_DERP_MAP_URL. The list marks the relay as insecure
// for tests, which is what lets it skip TLS verification: tm itself has no
// test-only setting.
func Relay(tb testing.TB) string {
	tb.Helper()

	dm := integration.RunDERPAndSTUN(tb, func(string, ...any) {}, "127.0.0.1")

	data, err := json.Marshal(dm)
	if err != nil {
		tb.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(data)
	}))
	tb.Cleanup(srv.Close)

	return srv.URL
}
