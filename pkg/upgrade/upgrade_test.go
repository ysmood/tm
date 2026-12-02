//go:build unix

package upgrade_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/upgrade"
)

// latest is the fake releases page's latest release.
const latest = "v1.2.0"

// release is a fake releases page: its latest release is tag, whose tm prints
// version, and whose checksums say sum for the archive (its real one when
// empty).
type release struct {
	tag, version, sum string
}

// serve publishes r the way GitHub does, and returns the page's URL.
func (r release) serve(g got.G) string {
	bin := []byte("#!/bin/sh\necho " + r.version + "\n")
	archives := map[string][]byte{
		"tm_linux_amd64.tar.gz":  tarGz(g, "tm", bin),
		"tm_windows_amd64.zip":   zipped(g, "tm.exe", bin),
		"tm_darwin_arm64.tar.gz": tarGz(g, "tm", bin),
	}

	var sums bytes.Buffer

	for name, data := range archives {
		sum := sha256.Sum256(data)
		hexSum := hex.EncodeToString(sum[:])

		if r.sum != "" {
			hexSum = r.sum
		}

		sums.WriteString(hexSum)
		sums.WriteString("  ")
		sums.WriteString(name)
		sums.WriteString("\n")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/latest", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/tag/"+r.tag, http.StatusFound)
	})
	mux.HandleFunc("/download/"+r.tag+"/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(sums.Bytes())
	})

	for name, data := range archives {
		mux.HandleFunc("/download/"+r.tag+"/"+name, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(data)
		})
	}

	srv := httptest.NewServer(mux)
	g.Cleanup(srv.Close)

	return srv.URL
}

func tarGz(g got.G, name string, data []byte) []byte {
	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	g.E(tw.WriteHeader(&tar.Header{Name: "README.md", Mode: 0o644, Size: 2}))
	_, err := tw.Write([]byte("hi"))
	g.E(err)
	g.E(tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data))}))
	_, err = tw.Write(data)
	g.E(err)
	g.E(tw.Close())
	g.E(gz.Close())

	return buf.Bytes()
}

func zipped(g got.G, name string, data []byte) []byte {
	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	g.E(err)
	_, err = w.Write(data)
	g.E(err)
	g.E(zw.Close())

	return buf.Bytes()
}

// installed is a tm binary at bin/tm, reached through the symlink link/tm as a
// package manager would install it, returning the symlink.
func installed(g got.G, t *testing.T) (link, target string) {
	dir := t.TempDir()
	target = filepath.Join(dir, "bin", "tm")
	link = filepath.Join(dir, "link", "tm")

	g.E(os.MkdirAll(filepath.Dir(target), 0o755))
	g.E(os.MkdirAll(filepath.Dir(link), 0o755))
	g.E(os.WriteFile(target, []byte("old"), 0o755))
	g.E(os.Symlink(target, link))

	return link, target
}

func upgrader(url, exe, current string) *upgrade.Upgrader {
	return &upgrade.Upgrader{URL: url, Exe: exe, Current: current, OS: "linux", Arch: "amd64"}
}

// The latest release replaces the binary the symlink names, which keeps
// pointing at it, and nothing else is left beside it.
func TestUpgrade(t *testing.T) {
	g := got.T(t)
	link, target := installed(g, t)
	url := release{tag: latest, version: latest}.serve(g)

	from, to, err := upgrader(url, link, "v1.1.0").Upgrade(g.Context())
	g.E(err)
	g.Eq(from, "v1.1.0")
	g.Eq(to, latest)

	data, err := os.ReadFile(link)
	g.E(err)
	g.Has(string(data), "echo v1.2.0")

	info, err := os.Lstat(link)
	g.E(err)
	g.True(info.Mode()&os.ModeSymlink != 0)

	entries, err := os.ReadDir(filepath.Dir(target))
	g.E(err)
	g.Len(entries, 1)
}

// Nothing changes when this tm is the latest release already, or newer.
func TestUpgradeUpToDate(t *testing.T) {
	g := got.T(t)
	link, _ := installed(g, t)
	url := release{tag: latest, version: latest}.serve(g)

	for _, current := range []string{latest, "v1.3.0"} {
		from, to, err := upgrader(url, link, current).Upgrade(g.Context())
		g.E(err)
		g.Eq(to, from)
	}

	data, err := os.ReadFile(link)
	g.E(err)
	g.Eq(string(data), "old")
}

// A download that fails a check leaves the old binary, and nothing else.
func TestUpgradeChecks(t *testing.T) {
	g := got.T(t)

	for _, r := range []release{
		{tag: latest, version: latest, sum: "00"}, // a corrupt download
		{tag: latest, version: "v9.9.9"},          // not the release it claims
	} {
		link, target := installed(g, t)

		_, _, err := upgrader(r.serve(g), link, "v1.1.0").Upgrade(g.Context())
		g.Err(err)

		data, err := os.ReadFile(link)
		g.E(err)
		g.Eq(string(data), "old")

		entries, err := os.ReadDir(filepath.Dir(target))
		g.E(err)
		g.Len(entries, 1)
	}
}

// A tm that isn't a release is left to be upgraded the way it was built.
func TestUpgradeDevBuild(t *testing.T) {
	g := got.T(t)
	link, _ := installed(g, t)

	_, _, err := upgrader("http://unused.invalid", link, "").Upgrade(g.Context())
	g.Is(err, upgrade.ErrDevBuild)
}
