package worker

import (
	"slices"
	"strings"
	"testing"

	"github.com/ysmood/got"
	"github.com/ysmood/tm/pkg/config"
	"github.com/ysmood/tm/pkg/store"
)

// sessionEnv sets TM_SESSION and TM_NAMESPACE to the session's own identity,
// replacing any values inherited from an outer session so a nested tm reports the
// session it is actually in rather than a stale inherited one.
func TestSessionEnv(t *testing.T) {
	g := got.T(t)

	// Inherited values from an outer session that must not leak through.
	t.Setenv(config.EnvSession, "outer-id")
	t.Setenv(config.EnvNamespace, "outer-ns")

	env := sessionEnv(store.Session{ID: "inner-id", Namespace: "work"})

	g.True(slices.Contains(env, config.EnvSession+"=inner-id"))
	g.True(slices.Contains(env, config.EnvNamespace+"=work"))
	g.True(!slices.Contains(env, config.EnvSession+"=outer-id"))
	g.True(!slices.Contains(env, config.EnvNamespace+"=outer-ns"))
}

// A session with no namespace (e.g. an older record) sets no TM_NAMESPACE rather
// than an empty one, and still drops any inherited value.
func TestSessionEnvNoNamespace(t *testing.T) {
	g := got.T(t)

	t.Setenv(config.EnvNamespace, "outer-ns")

	env := sessionEnv(store.Session{ID: "inner-id"})

	for _, e := range env {
		g.True(e != config.EnvNamespace+"=")
		g.True(e != config.EnvNamespace+"=outer-ns")
	}
}

// Like tmux's panes, a session reports TERM_PROGRAM=tm, in place of the
// terminal tm was started in — which keeps macOS's shell startup from loading
// Terminal.app's session save and restore — and doesn't inherit the TMUX of a
// tmux tm was started in. What names the window passes through, as in tmux.
func TestSessionEnvTermProgram(t *testing.T) {
	g := got.T(t)

	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	t.Setenv("TERM_PROGRAM_VERSION", "455")
	t.Setenv("TMUX", "/tmp/tmux-501/default,1,0")
	t.Setenv("TMUX_PANE", "%1")
	t.Setenv("TERM_SESSION_ID", "w0t0p0:tab")

	env := sessionEnv(store.Session{ID: "id"})

	names := map[string]int{}

	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		names[name]++
	}

	g.True(slices.Contains(env, "TERM_PROGRAM=tm"))
	g.True(slices.Contains(env, "TERM_PROGRAM_VERSION="+termProgramVersion))
	g.Eq(names["TERM_PROGRAM"], 1)
	g.Eq(names["TERM_PROGRAM_VERSION"], 1)
	g.Eq(names["TMUX"], 0)
	g.Eq(names["TMUX_PANE"], 0)
	g.True(slices.Contains(env, "TERM_SESSION_ID=w0t0p0:tab"))
}
