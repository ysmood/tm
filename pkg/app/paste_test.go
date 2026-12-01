//go:build unix

package app_test

import (
	"strings"
	"testing"
)

// TestPasteFilters pastes into the real binary's menu the way a terminal does
// on Cmd-V (or Ctrl-Shift-V) once an app turns bracketed paste on: the text
// wrapped in the paste markers, here with the newline a copied line carries. It
// must land in the filter like typing, so Enter attaches the pasted session
// rather than the first one listed.
func TestPasteFilters(t *testing.T) {
	e := setupTM(t)
	e.spawn("alpha", "beta")

	tm := e.start()
	tm.must("beta")

	mark := tm.mark()
	tm.write("\x1b[200~beta\n\x1b[201~" + keyEnter)
	tm.mustFrom(mark, enteredMsg)

	entered := enteredMsg + " beta]"
	screen := tm.waitScreen(func(v *vt) bool { return strings.Contains(v.visible(), entered) })
	tm.Desc("the pasted session must be the one attached:\n%s", screen.visible()).
		Has(screen.visible(), entered)

	tm.detach()
	tm.waitExit()
}
