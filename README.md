# tm

A terminal session manager whose shells you can also use from your other machines. Sessions keep
running after you close the terminal, and there are no key-bindings to learn for scrolling, panes
or windows.

<img width="600" alt="Image" src="https://github.com/user-attachments/assets/d5caa2e7-8698-4a6b-a64f-3452067e2b5c" />

## Install

```bash
curl -fsSL https://raw.githubusercontent.com/ysmood/tm/main/install.sh | sh
```

For Linux, macOS, and Android in [Termux](https://termux.dev). Windows builds are on the
[releases page](https://github.com/ysmood/tm/releases). Or build from source:

```bash
go install github.com/ysmood/tm@latest
```

## Usage

Run `tm` and press `Ctrl-T` to start a new session. Inside it, press `Ctrl-\` to open the menu
again. To use this machine's sessions from another machine, run `/share-namespace` here and paste
the address it shows into `/connect` there.

Everything else is a command in the menu: type a few letters to fuzzy match it, then hit enter.

| Command             | What it does                                            |
| ------------------- | ------------------------------------------------------- |
| `<session name>`    | attach to a session                                     |
| `/new-session`      | start a new session (`Ctrl-T`)                          |
| `/rename-session`   | rename a session                                        |
| `/kill-session`     | end a session and delete it                             |
| `/history`          | page a session's scrollback                             |
| `/clear-history`    | wipe a session's scrollback                             |
| `/detach-session`   | back to the menu, the session keeps running (`Ctrl-\`)  |
| `/exit`             | leave tm, sessions keep running                         |
| `/use-namespace`    | switch to a group of sessions, or create one (`Ctrl-G`) |
| `/rename-namespace` | rename a namespace                                      |
| `/drop-namespace`   | delete a namespace                                      |
| `/share-namespace`  | share this namespace with another machine               |
| `/connect`          | add a namespace another machine shared                  |
| `/copy`             | copy a file or folder to or from another machine        |
| `/status`           | sessions, disk use and the server                       |
| `/service`          | start tm at login                                       |
| `/stop-server`      | stop tm's server, sessions keep running                 |
| `/self-upgrade`     | upgrade tm                                              |
| `/help`             | all keys and commands                                   |

A machine you share with can use those shells as you, so keep the address private.

How it all works: [DESIGN.md](DESIGN.md).
