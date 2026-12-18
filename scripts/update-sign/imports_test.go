package main

import (
	"os/exec"
	"strings"
	"testing"
)

// bannedImports are the network packages update-sign must not link, by any
// path. The signer runs on an offline machine; nothing it links should be able
// to open a connection. The update wire shapes come from pkg/updateschema,
// split out of pkg/schema for this (issue #3032), so there is no exception.
var bannedImports = map[string]bool{"net": true, "net/http": true, "crypto/tls": true}

// TestNoNetworkImports fails if update-sign reaches net, net/http or
// crypto/tls by any import path: its own imports, pkg/updateschema,
// internal/updatekeys, golang.org/x/crypto, golang.org/x/term, and every
// standard package they pull in. go list -deps gives the whole transitive
// graph of the non-test build.
func TestNoNetworkImports(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{join .Imports \" \"}}", ".")
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	graph := map[string][]string{}
	var self string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		graph[fields[0]] = fields[1:]
		self = fields[0] // go list -deps prints the named package last
	}
	if self != "github.com/njdaniel/conch/scripts/update-sign" {
		t.Fatalf("unexpected root package %q", self)
	}

	// The import path that reaches each package, for the failure message.
	from := map[string]string{self: ""}
	queue := []string{self}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, dep := range graph[p] {
			if _, seen := from[dep]; seen {
				continue
			}
			from[dep] = p
			queue = append(queue, dep)
		}
	}
	// The banned set is checked against every package go list -deps names,
	// implicit ones (runtime/cgo) included; the walk only explains the path.
	chain := func(p string) string {
		if _, reached := from[p]; !reached {
			return p + " (an implicit dependency)"
		}
		c := []string{p}
		for q := from[p]; q != ""; q = from[q] {
			c = append([]string{q}, c...)
		}
		return strings.Join(c, " -> ")
	}
	for p := range graph {
		if bannedImports[p] {
			t.Errorf("update-sign imports %s: %s", p, chain(p))
		}
	}
	// pkg/schema imports the network for unrelated wire shapes; the signer
	// uses pkg/updateschema instead and must not link pkg/schema at all.
	if _, linked := graph["github.com/njdaniel/conch/pkg/schema"]; linked {
		t.Errorf("update-sign imports pkg/schema: %s", chain("github.com/njdaniel/conch/pkg/schema"))
	}
	// The direct imports name no network package at all.
	for _, dep := range graph[self] {
		if dep == "net" || strings.HasPrefix(dep, "net/") || strings.Contains(dep, "/net/") {
			t.Errorf("update-sign imports %s directly", dep)
		}
	}
}
