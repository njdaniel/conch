package main

import (
	"os/exec"
	"strings"
	"testing"
)

// schemaPkg is the one known route to net and net/http: pkg/schema imports
// them for unrelated wire shapes (net.go, push.go and others), and
// update-sign needs it for the update types. Nothing in update-sign calls
// into them. Splitting the update types out of pkg/schema would remove this
// exemption (see the PR for #2975).
const schemaPkg = "github.com/njdaniel/conch/pkg/schema"

// TestNoNetworkImports fails if update-sign reaches net or net/http by any
// import path that does not pass through pkg/schema: its own imports,
// internal/updatekeys, golang.org/x/crypto, golang.org/x/term, and every
// standard package they pull in.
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
	banned := map[string]bool{"net": true, "net/http": true}

	// Every path from update-sign, with pkg/schema removed from the graph.
	from := map[string]string{self: ""}
	queue := []string{self}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, dep := range graph[p] {
			if dep == schemaPkg {
				continue
			}
			if _, seen := from[dep]; seen {
				continue
			}
			from[dep] = p
			queue = append(queue, dep)
		}
	}
	for b := range banned {
		if _, reached := from[b]; reached {
			chain := []string{b}
			for p := from[b]; p != ""; p = from[p] {
				chain = append([]string{p}, chain...)
			}
			t.Errorf("update-sign imports %s without pkg/schema: %s", b, strings.Join(chain, " -> "))
		}
	}
	// The direct imports name no network package at all.
	for _, dep := range graph[self] {
		if dep == "net" || strings.HasPrefix(dep, "net/") || strings.Contains(dep, "/net/") {
			t.Errorf("update-sign imports %s directly", dep)
		}
	}
}
