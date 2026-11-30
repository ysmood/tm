package client

import (
	"errors"
	"strings"

	"github.com/ysmood/tm/pkg/proto"
)

// ResolveNamespace finds the namespace s names among list: s may be a
// namespace's name or a prefix of its id. It reports found=false when nothing
// matches, and an error naming the candidates when more than one does.
func ResolveNamespace(list []proto.Namespace, s string) (ns proto.Namespace, found bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return proto.Namespace{}, false, nil
	}

	var hits []proto.Namespace

	for _, n := range list {
		if n.Name == s || strings.HasPrefix(n.ID, s) {
			hits = append(hits, n)
		}
	}

	switch len(hits) {
	case 0:
		return proto.Namespace{}, false, nil
	case 1:
		return hits[0], true, nil
	}

	names := DisplayNames(hits, "")
	cands := make([]string, 0, len(hits))

	for _, n := range hits {
		cands = append(cands, names[n.ID]+" "+shortID(n.ID))
	}

	return proto.Namespace{}, false, errors.New("namespace " + s + " is ambiguous: " + strings.Join(cands, ", "))
}

// DisplayNames maps each namespace's id to the label it is shown with. That is
// its name, unless another namespace in list shares the name: then it carries the
// host it lives on ("work (devbox)"; localHost for local ones), or a short id
// when the hosts clash too ("ubuntu (3f2a)").
func DisplayNames(list []proto.Namespace, localHost string) map[string]string {
	host := func(n proto.Namespace) string {
		if n.Remote != nil {
			return n.Remote.Host
		}

		return localHost
	}

	byName := map[string][]proto.Namespace{}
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

// DefaultNamespace finds the local namespace tm starts in among list.
func DefaultNamespace(list []proto.Namespace) (proto.Namespace, bool) {
	for _, n := range list {
		if n.Default && !n.IsRemote() {
			return n, true
		}
	}

	return proto.Namespace{}, false
}
