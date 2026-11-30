// Command tm is a lightweight terminal multiplexer manager. Running it with no
// arguments opens the interactive menu, starting tm's server in the background
// when it isn't running. `tm server` runs that server in the foreground, and
// `tm server --stop` stops it; the hidden __worker subcommand runs one session.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/ysmood/tm/pkg/app"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "server":
			fs := flag.NewFlagSet("server", flag.ExitOnError)
			stop := fs.Bool("stop", false, "stop the running server; sessions keep running")
			_ = fs.Parse(os.Args[2:])

			exit(app.RunServer(*stop), "server")

			return
		case "__worker":
			exit(app.RunWorker(sessionID("worker", os.Args[2:])), "worker")

			return
		}
	}

	exit(app.Run(), "")
}

// sessionID parses the --id flag the hidden __worker subcommand takes, naming
// the flag set after the subcommand (sub) so a usage error reports the right one.
func sessionID(sub string, args []string) string {
	fs := flag.NewFlagSet(sub, flag.ExitOnError)
	id := fs.String("id", "", "session id")
	_ = fs.Parse(args)

	return *id
}

func exit(err error, what string) {
	if err == nil {
		return
	}

	if what == "" {
		fmt.Fprintln(os.Stderr, "tm:", err)
	} else {
		fmt.Fprintf(os.Stderr, "tm %s: %v\n", what, err)
	}

	os.Exit(1)
}
