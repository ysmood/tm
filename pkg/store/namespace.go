package store

import (
	"errors"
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

// ResolveNamespace finds the namespace s names among list: s may be a
// namespace's name or a prefix of its id. It reports found=false when nothing
// matches, and an error naming the candidates when more than one does.
func ResolveNamespace(list []Namespace, s string) (ns Namespace, found bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Namespace{}, false, nil
	}

	var hits []Namespace

	for _, n := range list {
		if n.Name == s || strings.HasPrefix(n.ID, s) {
			hits = append(hits, n)
		}
	}

	switch len(hits) {
	case 0:
		return Namespace{}, false, nil
	case 1:
		return hits[0], true, nil
	}

	names := DisplayNames(hits, "")
	cands := make([]string, 0, len(hits))

	for _, n := range hits {
		cands = append(cands, names[n.ID]+" "+shortID(n.ID))
	}

	return Namespace{}, false, errors.New("namespace " + s + " is ambiguous: " + strings.Join(cands, ", "))
}

// DisplayNames maps each namespace's id to the label it is shown with. That is
// its name, unless another namespace in list shares the name: then it carries the
// host it lives on ("work (devbox)"; localHost for local ones), or a short id
// when the hosts clash too ("ubuntu (3f2a)").
func DisplayNames(list []Namespace, localHost string) map[string]string {
	host := func(n Namespace) string {
		if n.Remote != nil {
			return n.Remote.Host
		}

		return localHost
	}

	byName := map[string][]Namespace{}
	for _, n := range list {
		byName[n.Name] = append(byName[n.Name], n)
	}

	out := make(map[string]string, len(list))

	for _, n := range list {
		group := byName[n.Name]
		if len(group) == 1 {
			out[n.ID] = n.Name

			continue
		}

		suffix := host(n)

		for _, o := range group {
			if o.ID != n.ID && host(o) == suffix {
				suffix = shortID(n.ID)

				break
			}
		}

		if suffix == "" {
			suffix = shortID(n.ID)
		}

		out[n.ID] = n.Name + " (" + suffix + ")"
	}

	return out
}

// shortID is the first few characters of an id, enough to tell namespaces apart
// on screen.
func shortID(id string) string {
	const n = 4

	if len(id) <= n {
		return id
	}

	return id[:n]
}
