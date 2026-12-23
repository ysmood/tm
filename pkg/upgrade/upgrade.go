// Package upgrade replaces the tm binary with its latest release from GitHub:
// the archive for this OS and architecture, checked against the release's
// checksums, then swapped in for the old binary in one rename — a tm that is
// running keeps the old one until it restarts.
package upgrade

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/ysmood/tm/pkg/launch"
	"golang.org/x/mod/semver"
)

// Version is this tm's release tag, like v1.2.3, which a release build is
// stamped with (see .goreleaser.yaml).
var Version = ""

// Current is this tm's release, or "" for a build that isn't one: the tag a
// release is stamped with, or the module version `go install …@v1.2.3`
// records. A build from a checkout has a pseudo-version, which isn't one.
func Current() string {
	v := Version
	if v == "" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			v = bi.Main.Version
		}
	}

	if !isRelease(v) {
		return ""
	}

	return v
}

// Describe names this tm's version for people: its release, or what the build
// recorded otherwise.
func Describe() string {
	if v := Current(); v != "" {
		return v
	}

	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}

	return "(devel)"
}

// isRelease reports whether v is a release's tag: a semantic version with no
// pre-release or build part.
func isRelease(v string) bool {
	return semver.IsValid(v) && semver.Canonical(v) == v && semver.Prerelease(v) == ""
}

// DefaultURL is where tm's releases are published.
const DefaultURL = "https://github.com/ysmood-org/tm/releases"

// maxDownload bounds what a release archive may weigh.
const maxDownload = 256 << 20

// Upgrader replaces a tm binary with the latest release.
type Upgrader struct {
	// URL is the releases page, DefaultURL when empty: the latest release is
	// what URL/latest redirects to, and its files are under URL/download/<tag>.
	URL string
	// Exe is the binary to replace; a symlink is followed to the file it
	// names.
	Exe string
	// Current is the release Exe is, "" when it isn't one (see Current).
	Current string
	// OS and Arch pick the archive, runtime.GOOS and runtime.GOARCH when empty.
	OS, Arch string
	// Client fetches the release, http.DefaultClient when nil.
	Client *http.Client
}

// ErrDevBuild is an upgrade of a tm that isn't a release, which the upgrade
// would replace with one: it is better upgraded the way it was built.
var ErrDevBuild = errors.New("this tm isn't a release build: upgrade it the way it was built")

// Upgrade replaces u.Exe with the latest release, returning the version it was
// and the version it is now — the same one when it was the latest already, or
// newer than the latest.
func (u *Upgrader) Upgrade(ctx context.Context) (from, to string, err error) {
	from = u.Current
	if from == "" {
		return "", "", ErrDevBuild
	}

	to, err = u.latest(ctx)
	if err != nil {
		return from, "", fmt.Errorf("find the latest release: %w", err)
	}

	if semver.Compare(to, from) <= 0 {
		return from, from, nil
	}

	bin, err := u.download(ctx, to)
	if err != nil {
		return from, "", fmt.Errorf("download %s: %w", to, err)
	}

	if err := install(ctx, u.Exe, bin, to); err != nil {
		return from, "", err
	}

	refreshSkill(ctx, u.Exe)

	return from, to, nil
}

// refreshSkill has the release now at exe rewrite the agent skill a tm before
// it installed (see `tm skill install`), so that the skill describes the
// commands of the tm there is. The release does it, not this process, which
// carries the skill of the tm it was built as. It is tried and no more: a
// skill left as it was is no reason to call the upgrade failed.
func refreshSkill(ctx context.Context, exe string) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	_ = launch.CommandContext(ctx, exe, []string{"skill", "install", "--refresh"}, nil).Run()
}

func (u *Upgrader) url() string {
	if u.URL != "" {
		return strings.TrimSuffix(u.URL, "/")
	}

	return DefaultURL
}

func (u *Upgrader) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}

	return http.DefaultClient
}

// latest finds the latest release's tag from where URL/latest redirects to,
// …/tag/<tag>, which needs no API token and has no rate limit.
func (u *Upgrader) latest(ctx context.Context) (string, error) {
	c := *u.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.url()+"/latest", nil)
	if err != nil {
		return "", err
	}

	res, err := c.Do(req)
	if err != nil {
		return "", err
	}

	_ = res.Body.Close()

	loc := res.Header.Get("Location")
	if res.StatusCode < 300 || res.StatusCode > 399 || loc == "" {
		return "", fmt.Errorf("%s/latest answered %s, not a redirect to the release", u.url(), res.Status)
	}

	tag := path.Base(loc)
	if !isRelease(tag) {
		return "", fmt.Errorf("the latest release has no version tag: %s", loc)
	}

	return tag, nil
}

// asset is the release archive for u's OS and architecture, and the name of
// the binary in it.
func (u *Upgrader) asset() (archive, bin string) {
	goos, arch := u.OS, u.Arch
	if goos == "" {
		goos = runtime.GOOS
	}

	if arch == "" {
		arch = runtime.GOARCH
	}

	if goos == "windows" {
		return "tm_windows_" + arch + ".zip", "tm.exe"
	}

	return "tm_" + goos + "_" + arch + ".tar.gz", "tm"
}

// download fetches release tag's archive, checks it against the release's
// checksums, and returns the binary in it.
func (u *Upgrader) download(ctx context.Context, tag string) ([]byte, error) {
	archive, bin := u.asset()
	base := u.url() + "/download/" + tag + "/"

	sums, err := u.fetch(ctx, base+"checksums.txt")
	if err != nil {
		return nil, err
	}

	want, err := checksum(sums, archive)
	if err != nil {
		return nil, err
	}

	data, err := u.fetch(ctx, base+archive)
	if err != nil {
		return nil, err
	}

	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != want {
		return nil, fmt.Errorf("%s doesn't match its checksum", archive)
	}

	if strings.HasSuffix(archive, ".zip") {
		return fromZip(data, bin)
	}

	return fromTarGz(data, bin)
}

// fetch GETs url.
func (u *Upgrader) fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	res, err := u.client().Do(req)
	if err != nil {
		return nil, err
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, res.Status)
	}

	data, err := io.ReadAll(io.LimitReader(res.Body, maxDownload+1))
	if err != nil {
		return nil, err
	}

	if len(data) > maxDownload {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, maxDownload)
	}

	return data, nil
}

// checksum finds name's SHA-256 in a checksums.txt: lines of "<hex>  <name>".
func checksum(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[1] == name {
			return strings.ToLower(f[0]), nil
		}
	}

	return "", fmt.Errorf("%s isn't listed in checksums.txt", name)
}

// fromTarGz returns file name from a .tar.gz archive.
func fromTarGz(data []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	tr := tar.NewReader(gz)

	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the archive has no %s", name)
		} else if err != nil {
			return nil, err
		}

		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == name {
			return io.ReadAll(io.LimitReader(tr, maxDownload))
		}
	}
}

// fromZip returns file name from a .zip archive.
func fromZip(data []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}

	for _, f := range zr.File {
		if f.Mode().IsRegular() && path.Base(f.Name) == name {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}

			defer func() { _ = rc.Close() }()

			return io.ReadAll(io.LimitReader(rc, maxDownload))
		}
	}

	return nil, fmt.Errorf("the archive has no %s", name)
}

// checkTimeout bounds running the new binary to check it.
const checkTimeout = 10 * time.Second

// install puts bin, release tag's binary, in place of exe — following a
// symlink to the file it names. bin is written next to it first, and run to
// check it is tag's and starts on this machine, so a bad download never
// replaces a working tm; then it is renamed over exe in one step.
func install(ctx context.Context, exe string, bin []byte, tag string) error {
	target, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}

	info, err := os.Stat(target)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), ".tm-new-*"+filepath.Ext(target))
	if err != nil {
		return fmt.Errorf("can't write next to %s: %w", target, err)
	}

	done := false

	defer func() {
		if !done {
			_ = os.Remove(tmp.Name())
		}
	}()

	_, err = tmp.Write(bin)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = os.Chmod(tmp.Name(), info.Mode().Perm()|0o111)
	}

	if err != nil {
		return err
	}

	if err := check(ctx, tmp.Name(), tag); err != nil {
		return err
	}

	if err := swap(tmp.Name(), target); err != nil {
		return fmt.Errorf("replace %s: %w", target, err)
	}

	done = true

	return nil
}

// check runs the binary at bin to ask its version, which must be tag.
func check(ctx context.Context, bin, tag string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	out, err := launch.CommandContext(ctx, bin, []string{"version"}, nil).Output()
	if err != nil {
		return fmt.Errorf("the downloaded tm doesn't run here: %w", err)
	}

	if got := strings.TrimSpace(string(out)); got != tag {
		return fmt.Errorf("the downloaded tm says it is %q, not %s", got, tag)
	}

	return nil
}
