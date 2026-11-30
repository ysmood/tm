package store

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// HostName is the name a fresh home gives its default namespace: this machine's
// short hostname, lowercased, or "local" when there is none worth showing.
//
// On darwin it asks scutil for the LocalHostName, the stable name set in the
// Sharing settings: os.Hostname there can return whatever the network's DHCP
// server assigned, which changes from one network to the next.
func HostName() string {
	var h string

	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("scutil", "--get", "LocalHostName").Output(); err == nil {
			h = string(out)
		}
	}

	if strings.TrimSpace(h) == "" {
		h, _ = os.Hostname()
	}

	return normalizeHost(h)
}

// normalizeHost cuts a hostname at its first dot and lowercases it, falling back
// to "local" for an empty name or "localhost", which say nothing about the
// machine.
func normalizeHost(h string) string {
	h, _, _ = strings.Cut(strings.TrimSpace(h), ".")
	h = strings.ToLower(h)

	if h == "" || h == "localhost" {
		return "local"
	}

	return h
}
