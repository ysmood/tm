package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ysmood/got"

	"github.com/ysmood/tm/pkg/config"
)

// testPATH is the PATH the tests' services are installed from.
const testPATH = "PATH=/bin"

// testService is the service for a home under a temporary user home, with the
// given environment, its service manager faked by fake.
func testService(t *testing.T, homeName string, environ []string) (*Service, *fakeManager) {
	t.Helper()

	home := t.TempDir()
	p := config.Paths{Home: filepath.Join(home, homeName), Runtime: filepath.Join(home, "run")}

	s, err := newService("/opt/tm bin/tm", p, environ, home, filepath.Join(home, ".config"))
	got.T(t).E(err)

	f := &fakeManager{}
	s.run = f.run
	s.lingerDir = filepath.Join(home, "linger")

	return s, f
}

// testExe is an executable file standing in for a tm binary that is there.
func testExe(t *testing.T) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "tm")
	got.T(t).E(os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755))

	return p
}

// fakeManager stands in for a service manager's command, recording each call.
type fakeManager struct {
	calls []string
	// answer gives a call's output and error; nil answers every call with
	// nothing, successfully.
	answer func(call string) (string, error)
}

func (f *fakeManager) run(name string, args ...string) (string, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, call)

	if f.answer == nil {
		return "", nil
	}

	return f.answer(call)
}

// The default home's service is plain "tm", with nothing of tm's own to pin;
// any other home's is named after it and tells the server where it is.
func TestServiceNameAndEnv(t *testing.T) {
	g := got.T(t)

	environ := []string{"PATH=/usr/bin:/opt/bin", "TERM=xterm", "TM_DERP_MAP_URL=http://relay/derp.json", "LANG=C.UTF-8"}

	def, _ := testService(t, ".tm", environ)
	g.Eq(def.Name, "tm")
	g.Has(def.Env, "TM_DERP_MAP_URL=http://relay/derp.json")

	for _, kv := range def.Env {
		g.False(strings.HasPrefix(kv, config.EnvHome+"="))
		g.False(strings.HasPrefix(kv, "TERM=")) // the terminal's own, not a service's
	}

	other, _ := testService(t, "other", append(environ, config.EnvRuntime+"=/run/tm"))
	g.Eq(other.Name, "tm-"+other.Paths.HomeHash())
	g.Has(other.Env, config.EnvHome+"="+other.Paths.Home)
	g.Has(other.Env, config.EnvRuntime+"=/run/tm")
}

// The launchd agent runs `tm server` with the pinned environment, escaped as
// XML, and leaves the sessions' workers alone when launchd stops it.
func TestLaunchdPlist(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, "a&b", []string{"PATH=/bin:<x>"})
	plist := s.launchdPlist()

	g.Has(plist, "<string>io.github.ysmood.tm-"+s.Paths.HomeHash()+"</string>")
	g.Has(plist, "<string>/opt/tm bin/tm</string>\n\t\t<string>server</string>")
	g.Has(plist, "<key>PATH</key>\n\t\t<string>/bin:&lt;x&gt;</string>")
	g.Has(plist, "a&amp;b")
	g.Has(plist, "<key>AbandonProcessGroup</key>\n\t<true/>")
	g.Has(plist, "<key>SuccessfulExit</key>\n\t\t<false/>")
	g.Has(plist, "<key>ProcessType</key>\n\t<string>Interactive</string>")

	lintPlist(t, s, plist)
}

// The job a server is started on demand with is the agent's, under a label of
// its own, telling the server where its home and sockets are — those the tm
// asking for it uses, whatever its environment says — and not kept alive.
func TestJobPlist(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, ".tm", []string{testPATH, config.EnvRuntime + "=/elsewhere"})
	plist := s.jobPlist()

	g.Has(plist, "<string>io.github.ysmood.tm-server</string>")
	g.Has(plist, "<key>TM_HOME</key>\n\t\t<string>"+s.Paths.Home+"</string>")
	g.Has(plist, "<key>TM_RUNTIME</key>\n\t\t<string>"+s.Paths.Runtime+"</string>")
	g.False(strings.Contains(plist, "/elsewhere"))
	g.Has(plist, "<key>ProcessType</key>\n\t<string>Interactive</string>")
	g.Has(plist, "<key>AbandonProcessGroup</key>\n\t<true/>")
	g.False(strings.Contains(plist, "KeepAlive"))

	lintPlist(t, s, plist)
}

// lintPlist checks plist is one launchd can read, where plutil is there to say.
func lintPlist(t *testing.T, s *Service, plist string) {
	t.Helper()

	g := got.T(t)

	plutil, err := exec.LookPath("plutil")
	if err != nil {
		return
	}

	path := filepath.Join(t.TempDir(), "tm.plist")
	g.E(s.installFile(path, plist))

	out, err := exec.Command(plutil, "-lint", path).CombinedOutput()
	g.Desc("%s", out).E(err)
}

// The transient unit a server is started on demand with runs `tm server` as the
// installed unit does: in the home, logging to the server log, stopping only the
// server, and with the home and sockets the tm asking for it uses.
func TestSystemdRunArgs(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, "other", []string{testPATH, config.EnvRuntime + "=/elsewhere"})
	args := s.systemdRunArgs("tm-x.service")

	g.Has(args, "--unit=tm-x.service")
	g.Has(args, "--collect")
	g.Has(args, "--working-directory="+s.Paths.Home)
	g.Has(args, "--property=StandardOutput=append:"+s.Paths.ServerLog())
	g.Has(args, "--property=KillMode=process")
	g.Has(args, "--setenv="+testPATH)
	g.Has(args, "--setenv="+config.EnvHome+"="+s.Paths.Home)
	g.Has(args, "--setenv="+config.EnvRuntime+"="+s.Paths.Runtime)
	g.False(slices.Contains(args, "--setenv="+config.EnvRuntime+"=/elsewhere"))
	g.Eq(args[len(args)-3:], []string{"--", "/opt/tm bin/tm", "server"})
}

// The systemd unit runs `tm server` with the pinned environment, escaped for
// systemd, and stops only the server, never the sessions' workers.
func TestSystemdUnit(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, "50% off", []string{`PATH=/bin:/a "b"`})
	s.Exe = `/opt/$tm/tm`
	unit := s.systemdUnit()

	g.Has(unit, `ExecStart="/opt/$$tm/tm" server`)
	g.Has(unit, `Environment="PATH=/bin:/a \"b\""`)
	g.Has(unit, `Environment="TM_HOME=`+strings.ReplaceAll(s.Paths.Home, "%", "%%")+`"`)
	g.Has(unit, "WorkingDirectory="+strings.ReplaceAll(s.Paths.Home, "%", "%%")+"\n")
	g.Has(unit, "KillMode=process\n")
	g.Has(unit, "Restart=on-failure\n")
	g.Has(unit, "WantedBy=default.target\n")

	// Verifying needs systemd-analyze, and a user runtime directory for it to
	// start a user manager in.
	analyze, err := exec.LookPath("systemd-analyze")
	if err != nil || os.Getenv("XDG_RUNTIME_DIR") == "" {
		return
	}

	// systemd-analyze checks the binary is there, at the path the unit's
	// escaping gives back.
	dir := filepath.Join(t.TempDir(), "50% bin")
	g.E(os.MkdirAll(dir, 0o755))

	s.Exe = filepath.Join(dir, "tm")
	g.E(os.WriteFile(s.Exe, []byte("#!/bin/sh\n"), 0o755)) //nolint:gosec // an executable stand-in
	unit = s.systemdUnit()

	path := filepath.Join(t.TempDir(), s.Name+".service")
	g.E(s.installFile(path, unit))

	out, err := exec.Command(analyze, "--user", "verify", path).CombinedOutput()
	g.Desc("%s", out).E(err)
}

// The Windows Run entry runs `tm server --detach`, through cmd.exe only when the
// server needs an environment of its own, and refuses what cmd.exe would mangle.
func TestRunCommand(t *testing.T) {
	g := got.T(t)

	s, _ := testService(t, ".tm", nil)
	s.Exe = `C:\Program Files\tm\tm.exe`

	cmd, err := s.runCommand()
	g.E(err)
	g.Eq(cmd, `"C:\Program Files\tm\tm.exe" server --detach`)

	s.Env = []string{`TM_HOME=C:\Users\me\tm home`, "TM_DERP_MAP_URL=http://relay/a?b&c"}
	cmd, err = s.runCommand()
	g.E(err)
	g.Eq(cmd, `cmd.exe /d /c set "TM_HOME=C:\Users\me\tm home"&& set "TM_DERP_MAP_URL=http://relay/a?b&c"&& `+
		`"C:\Program Files\tm\tm.exe" server --detach`)

	s.Env = []string{`TM_HOME=C:\100%`}
	_, err = s.runCommand()
	g.Is(err, errCmdUnsafe)
}

// A service manager's command that doesn't answer is killed once runTimeout
// passes, so tm never waits on it for good.
func TestRunTimeout(t *testing.T) {
	g := got.T(t)

	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("no sleep")
	}

	old := runTimeout
	runTimeout = 100 * time.Millisecond

	t.Cleanup(func() { runTimeout = old })

	_, err := run("sleep", "10")
	g.Has(err.Error(), "no answer in 100ms")
}
