// Command tm is a terminal session manager whose shells can also be used from
// other machines (see `/share-namespace` in its menu). Running it with no
// arguments opens the interactive menu, starting tm's server in the background
// when it isn't running. `tm server` runs that server in the foreground,
// `tm server --stop` stops it and `tm server --restart` restarts it; `tm service
// install` has it start at login; `tm version` prints its version. The hidden
// __worker subcommand runs one session.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/ysmood/tm/pkg/app"
	"github.com/ysmood/tm/pkg/upgrade"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "server":
			exit(runServer(os.Args[2:]), "server")

			return
		case "service":
			exit(runService(os.Args[2:]), "service")

			return
		case "version", "--version":
			_, _ = fmt.Fprintln(os.Stdout, upgrade.Describe())

			return
		case "__worker":
			exit(app.RunWorker(sessionID("worker", os.Args[2:])), "worker")

			return
		}
	}

	exit(app.Run(), "")
}

// runServer parses `tm server [--stop|--restart|--detach]`.
func runServer(args []string) error {
	fs := flag.NewFlagSet("server", flag.ExitOnError)
	stop := fs.Bool("stop", false, "stop the running server; sessions keep running")
	restart := fs.Bool("restart", false,
		"restart the server from this tm binary, e.g. after upgrading it; sessions keep running")
	detach := fs.Bool("detach", false, "start the server in the background, unless it is running")
	_ = fs.Parse(args)

	mode := app.ServerRun

	for _, f := range []struct {
		set  bool
		mode app.ServerMode
	}{{*stop, app.ServerStop}, {*restart, app.ServerRestart}, {*detach, app.ServerDetach}} {
		if !f.set {
			continue
		}

		if mode != app.ServerRun {
			return errors.New("use only one of --stop, --restart and --detach")
		}

		mode = f.mode
	}

	return app.RunServer(mode)
}

// runService parses `tm service [install|uninstall|status]`.
func runService(args []string) error {
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	fs.Usage = func() {
		_, _ = fmt.Fprint(fs.Output(), `usage: tm service [install|uninstall|status]

Sets tm's server up to start at login: a launchd agent on macOS, a systemd user
unit on Linux, a Run entry in the registry on Windows.

  install    the service and start the server
  uninstall  remove the service; sessions keep running
  status     show whether it is installed and the server running (the default)
`)
	}
	_ = fs.Parse(args)

	if fs.NArg() > 1 {
		fs.Usage()
		os.Exit(2)
	}

	return app.RunService(fs.Arg(0), os.Stdout)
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
