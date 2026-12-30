// Package archguard defines fail-closed repository architecture checks.
package archguard

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

const expectedModule = "github.com/zhizhishu/moxia"
const sizeLimit = 500

// importEdge identity is the slash-normalized repository-relative source file
// plus the complete import path. Line numbers and import aliases are not identity.
type importEdge struct {
	file string
	path string
}

func (e importEdge) key() string    { return e.file + "\x00" + e.path }
func (e importEdge) String() string { return e.file + " -> " + e.path }

func within(value, subtree string) bool {
	return value == subtree || strings.HasPrefix(value, subtree+"/")
}

func forbiddenImport(edge importEdge) bool {
	const prefix = expectedModule + "/internal/"
	if !strings.HasPrefix(edge.path, prefix) || !strings.HasPrefix(edge.file, "internal/") {
		return false
	}
	source := strings.TrimPrefix(path.Dir(edge.file), "internal/")
	target := strings.TrimPrefix(edge.path, prefix)
	if strings.HasPrefix(source, "admin/") {
		src := strings.Split(source, "/")
		dst := strings.Split(target, "/")
		if len(dst) >= 3 && dst[0] == "admin" && dst[1] != src[1] && dst[2] == "internal" {
			return true
		}
	}
	if within(source, "admin") && within(target, "relay/internal") {
		return true
	}
	if within(source, "relay") && within(target, "admin") {
		return true
	}
	if within(source, "model") && (within(target, "relay") || within(target, "transformer")) {
		return true
	}
	if within(source, "client") && within(target, "op") {
		return true
	}
	if within(source, "relay") && within(target, "server") {
		return true
	}
	outbound := func(value string) bool {
		return within(value, "client") || within(value, "relay") || within(value, "transformer")
	}
	return (within(source, "telemetry") && outbound(target)) ||
		(outbound(source) && within(target, "telemetry"))
}

func checkImports(edges, exceptions []importEdge) []string {
	var issues []string
	legacy := make(map[string]importEdge, len(exceptions))
	for i, edge := range exceptions {
		if i > 0 && exceptions[i-1].key() >= edge.key() {
			issues = append(issues, "import exceptions must be strictly sorted: "+edge.String())
		}
		if !forbiddenImport(edge) {
			issues = append(issues, "exception is not forbidden: "+edge.String())
		}
		legacy[edge.key()] = edge
	}
	seen := make(map[string]bool)
	for _, edge := range edges {
		if !forbiddenImport(edge) {
			continue
		}
		seen[edge.key()] = true
		if _, ok := legacy[edge.key()]; !ok {
			issues = append(issues, "new forbidden import: "+edge.String())
		}
	}
	for key, edge := range legacy {
		if !seen[key] {
			issues = append(issues, "stale import exception: "+edge.String())
		}
	}
	sort.Strings(issues)
	return issues
}

type sizeCap struct {
	file  string
	lines int
}

// Only the default size limit is advisory. Explicit legacy caps remain binding.
func checkSizes(sizes map[string]int, caps []sizeCap) (issues, warnings []string) {
	limits := make(map[string]int, len(caps))
	for i, cap := range caps {
		if i > 0 && caps[i-1].file >= cap.file {
			issues = append(issues, "size caps must be strictly sorted: "+cap.file)
		}
		if cap.lines <= sizeLimit {
			issues = append(issues, "legacy size cap must exceed 500: "+cap.file)
		}
		limits[cap.file] = cap.lines
	}
	for file, lines := range sizes {
		limit, legacy := limits[file]
		if !legacy {
			if lines > sizeLimit {
				warnings = append(warnings, fmt.Sprintf("%s has %d physical lines, recommended maximum %d", file, lines, sizeLimit))
			}
			continue
		}
		if lines > limit {
			issues = append(issues, fmt.Sprintf("size cap exceeded: %s has %d physical lines, cap %d", file, lines, limit))
		}
	}
	sort.Strings(issues)
	sort.Strings(warnings)
	return issues, warnings
}

func checkMigrations(actual, baseline []string) []string {
	var issues []string
	want := make(map[string]bool, len(baseline))
	for i, name := range baseline {
		if i > 0 && baseline[i-1] >= name {
			issues = append(issues, "migration baseline must be strictly sorted: "+name)
		}
		want[name] = true
	}
	seen := make(map[string]bool, len(actual))
	for _, name := range actual {
		if seen[name] {
			issues = append(issues, "duplicate migration: "+name)
		}
		seen[name] = true
		if !want[name] {
			issues = append(issues, "extra migration: "+name)
		}
	}
	for name := range want {
		if !seen[name] {
			issues = append(issues, "missing migration: "+name)
		}
	}
	sort.Strings(issues)
	return issues
}
