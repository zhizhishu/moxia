package archguard

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestRepositoryArchitecture(t *testing.T) {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	edges, sizes, err := scanSources(root)
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := scanMigrations(root)
	if err != nil {
		t.Fatal(err)
	}
	// Explicitly approved additions; keep the historical P1 snapshot frozen.
	currentMigrations := append([]string(nil), legacyMigrationFiles...)
	currentMigrations = append(currentMigrations, "035.go", "035_test.go", "036.go", "036_test.go", "037.go", "037_test.go", "038.go", "038_test.go", "039.go", "039_test.go", "040.go", "040_test.go", "041.go", "041_test.go", "042.go", "042_test.go", "043.go", "043_test.go", "044.go", "044_test.go", "045.go", "045_test.go", "046.go", "046_test.go", "047.go", "047_test.go")
	currentMigrations = append(currentMigrations, "048.go", "048_test.go")
	currentMigrations = append(currentMigrations, "049.go")
	currentMigrations = append(currentMigrations, "050.go", "050_test.go")
	sort.Strings(currentMigrations)
	for _, check := range []struct {
		name string
		run  func() []string
	}{
		{"imports", func() []string { return checkImports(edges, legacyImportExceptions) }},
		{"sizes", func() []string {
			issues, warnings := checkSizes(sizes, legacySizeCaps)
			for _, warning := range warnings {
				t.Logf("warning: %s", warning)
			}
			return issues
		}},
		{"stale-size-caps", func() []string {
			issues, hints := staleSizeCaps(sizes, legacySizeCaps)
			for _, hint := range hints {
				t.Logf("%s", hint)
			}
			return issues
		}},
		{"migrations", func() []string { return checkMigrations(migrations, currentMigrations) }},
	} {
		t.Run(check.name, func(t *testing.T) {
			for _, issue := range check.run() {
				t.Error(issue)
			}
		})
	}
}

// staleSizeCaps checks the lower edge of each exemption. Growth remains the
// responsibility of checkSizes; unused headroom above sizeLimit is advisory.
func staleSizeCaps(sizes map[string]int, caps []sizeCap) (issues, hints []string) {
	for _, cap := range caps {
		actual, ok := sizes[cap.file]
		switch {
		case !ok:
			issues = append(issues, fmt.Sprintf("remove stale size cap: %s missing from scanned sources (cap %d)", cap.file, cap.lines))
		case actual <= sizeLimit:
			issues = append(issues, fmt.Sprintf("remove graduated size cap: %s has %d physical lines (cap %d)", cap.file, actual, cap.lines))
		case actual < cap.lines:
			hints = append(hints, fmt.Sprintf("can tighten size cap: %s has %d physical lines (cap %d)", cap.file, actual, cap.lines))
		}
	}
	sort.Strings(issues)
	sort.Strings(hints)
	return issues, hints
}

// Exercise both sides of graduation and the old hard ceiling separately.
func TestStaleSizeCaps(t *testing.T) {
	sizes := map[string]int{"empty": 0, "under": 499, "edge": 500, "exact": 501, "shrink": 501, "growth": 701}
	caps := []sizeCap{{"edge", 700}, {"empty", 700}, {"exact", 501}, {"gone", 700}, {"growth", 700}, {"shrink", 700}, {"under", 700}}
	issues, hints := staleSizeCaps(sizes, caps)
	want := []string{
		"remove graduated size cap: edge has 500 physical lines (cap 700)",
		"remove graduated size cap: empty has 0 physical lines (cap 700)",
		"remove graduated size cap: under has 499 physical lines (cap 700)",
		"remove stale size cap: gone missing from scanned sources (cap 700)",
	}
	if !reflect.DeepEqual(issues, want) {
		t.Errorf("stale caps: got %v, want %v", issues, want)
	}
	if want := []string{"can tighten size cap: shrink has 501 physical lines (cap 700)"}; !reflect.DeepEqual(hints, want) {
		t.Errorf("tightening hints: got %v, want %v", hints, want)
	}
	issues, warnings := checkSizes(sizes, caps)
	if len(issues) != 1 || !strings.Contains(issues[0], "growth") || len(warnings) != 0 {
		t.Errorf("legacy growth must fail: issues=%v warnings=%v", issues, warnings)
	}
	// A recreated path without its old exemption uses the advisory limit.
	issues, warnings = checkSizes(map[string]int{"gone": 501}, nil)
	if len(issues) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], "gone") {
		t.Errorf("recreated path: issues=%v warnings=%v", issues, warnings)
	}
}

func TestForbiddenImportRules(t *testing.T) {
	for _, tc := range []struct {
		name      string
		source    string
		target    string
		forbidden bool
	}{
		{"cross admin private root", "admin/users/a.go", "admin/keys/internal", true},
		{"cross admin private subtree", "admin/users/internal/deep/a.go", "admin/keys/internal/store", true},
		{"same admin private", "admin/users/api/a.go", "admin/users/internal/store", false},
		{"cross admin public", "admin/users/a.go", "admin/keys/api", false},
		{"private segment exact", "admin/users/a.go", "admin/keys/internalish/store", false},
		{"private segment position", "admin/users/a.go", "admin/keys/api/internal/store", false},
		{"admin root relay private", "admin/a.go", "relay/internal/store", true},
		{"admin relay private root", "admin/users/a.go", "relay/internal", true},
		{"admin relay private subtree", "admin/users/api/a.go", "relay/internal/store", true},
		{"admin relay public", "admin/users/a.go", "relay/requestaudit", false},
		{"admin relay private boundary", "admin/users/a.go", "relay/internalish", false},
		{"admin prefix boundary", "administrator/users/a.go", "relay/internal/store", false},
		{"relay admin root", "relay/a.go", "admin", true},
		{"relay subtree admin", "relay/sub/a.go", "admin/users/api", true},
		{"relay target boundary", "relay/a.go", "administrator/users", false},
		{"relay source boundary", "relayish/a.go", "admin/users", false},
		{"model relay", "model/a.go", "relay", true},
		{"model subtree relay", "model/sub/a.go", "relay/sub", true},
		{"model transformer", "model/a.go", "transformer/model", true},
		{"model source boundary", "modeltest/a.go", "transformer/model", false},
		{"model target boundary", "model/a.go", "transformerish/model", false},
		{"client op", "client/a.go", "op", true},
		{"client subtree op", "client/sub/a.go", "op/sub", true},
		{"client source boundary", "clientish/a.go", "op", false},
		{"client target boundary", "client/a.go", "operator", false},
		{"relay server", "relay/a.go", "server", true},
		{"relay subtree server", "relay/sub/a.go", "server/middleware", true},
		{"relay server boundary", "relay/a.go", "serverish", false},
		{"reverse model edge allowed", "transformer/model/a.go", "model", false},
		{"test files included", "client/sub/a_test.go", "op/sub", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edge := importEdge{"internal/" + tc.source, expectedModule + "/internal/" + tc.target}
			if got := forbiddenImport(edge); got != tc.forbidden {
				t.Fatalf("%s: forbidden=%v, want %v", edge, got, tc.forbidden)
			}
		})
	}
	t.Run("external module is not local", func(t *testing.T) {
		if forbiddenImport(importEdge{"internal/model/a.go", expectedModule + "-other/internal/relay"}) {
			t.Fatal("matched a different module")
		}
	})
}

func TestTelemetryBidirectionalBoundaries(t *testing.T) {
	for _, outbound := range []string{"client", "relay", "transformer"} {
		for _, suffix := range []string{"", "/deep/sub"} {
			for _, reverse := range []bool{false, true} {
				source, target := "telemetry"+suffix, outbound+suffix
				if reverse {
					source, target = target, source
				}
				t.Run(source+" to "+target, func(t *testing.T) {
					if !forbiddenImport(importEdge{"internal/" + source + "/a_test.go", expectedModule + "/internal/" + target}) {
						t.Fatal("telemetry boundary not enforced")
					}
				})
			}
		}
		for _, pair := range [][2]string{
			{"telemetryish", outbound}, {outbound, "telemetryish"},
			{"telemetry", outbound + "ish"}, {outbound + "ish", "telemetry"},
		} {
			t.Run(pair[0]+" to "+pair[1]+" allowed", func(t *testing.T) {
				if forbiddenImport(importEdge{"internal/" + pair[0] + "/a.go", expectedModule + "/internal/" + pair[1]}) {
					t.Fatal("matched a sibling prefix, not a subtree")
				}
			})
		}
	}
}

func TestSizeChecks(t *testing.T) {
	legacy := []sizeCap{{"internal/old.go", 700}}
	for _, tc := range []struct {
		name    string
		sizes   map[string]int
		caps    []sizeCap
		issue   string
		warning string
	}{
		{"new file over 500", map[string]int{"internal/new.go": 501}, nil, "", "internal/new.go"},
		{"new file at 500", map[string]int{"internal/new.go": 500}, nil, "", ""},
		{"legacy growth", map[string]int{"internal/old.go": 701}, legacy, "internal/old.go", ""},
		{"legacy unchanged", map[string]int{"internal/old.go": 700}, legacy, "", ""},
		{"legacy shrink", map[string]int{"internal/old.go": 600}, legacy, "", ""},
		{"legacy below threshold", map[string]int{"internal/old.go": 400}, legacy, "", ""},
		{"legacy deletion", nil, legacy, "", ""},
		{"mixed", map[string]int{"internal/new.go": 501, "internal/old.go": 701}, legacy, "internal/old.go", "internal/new.go"},
		{"invalid cap", nil, []sizeCap{{"internal/old.go", 500}}, "internal/old.go", ""},
		{"duplicate cap", nil, append(legacy, legacy...), "internal/old.go", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, warnings := checkSizes(tc.sizes, tc.caps)
			matches := func(got []string, file string) bool {
				if file == "" {
					return len(got) == 0
				}
				return len(got) == 1 && strings.Contains(got[0], file)
			}
			if !matches(issues, tc.issue) || !matches(warnings, tc.warning) {
				t.Fatalf("issues=%v warnings=%v, want issue for %q and warning for %q", issues, warnings, tc.issue, tc.warning)
			}
		})
	}
}

func TestPureCheckers(t *testing.T) {
	edge := importEdge{"internal/client/a.go", expectedModule + "/internal/op"}
	for _, tc := range []struct {
		name string
		run  func() []string
		want string
	}{
		{"forbidden import", func() []string { return checkImports([]importEdge{edge}, nil) }, "new forbidden import"},
		{"legacy import", func() []string { return checkImports([]importEdge{edge}, []importEdge{edge}) }, ""},
		{"stale exception", func() []string { return checkImports(nil, []importEdge{edge}) }, "stale import exception"},
		{"changed importing file", func() []string {
			moved := importEdge{"internal/client/b.go", edge.path}
			return checkImports([]importEdge{moved}, []importEdge{edge})
		}, "new forbidden import"},
		{"duplicate exception", func() []string { return checkImports([]importEdge{edge}, []importEdge{edge, edge}) }, "strictly sorted"},
		{"extra migration", func() []string { return checkMigrations([]string{"001.go", "002.go"}, []string{"001.go"}) }, "extra migration"},
		{"removed migration", func() []string { return checkMigrations(nil, []string{"001.go"}) }, "missing migration"},
		{"unchanged migration", func() []string { return checkMigrations([]string{"001.go"}, []string{"001.go"}) }, ""},
		{"test migration addition", func() []string { return checkMigrations([]string{"001.go", "001_test.go"}, []string{"001.go"}) }, "extra migration"},
		{"nested migration addition", func() []string { return checkMigrations([]string{"001.go", "sub/002.go"}, []string{"001.go"}) }, "extra migration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := tc.run()
			if tc.want == "" {
				if len(issues) != 0 {
					t.Fatalf("unexpected issues: %v", issues)
				}
			} else if !strings.Contains(strings.Join(issues, "\n"), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, issues)
			}
		})
	}
}

func TestSourceHelpers(t *testing.T) {
	t.Run("full syntax errors are fatal", func(t *testing.T) {
		_, err := parseImports("internal/client/a.go", []byte("package client\nimport \"fmt\"\nfunc broken( {\n"))
		if err == nil {
			t.Fatal("accepted invalid function body after valid imports")
		}
	})
	t.Run("AST imports preserve exact identity", func(t *testing.T) {
		data := "package client\n// import \"fake\"\nimport ( alias \"" + expectedModule + "/internal/op\"; _ `fmt` )\n"
		got, err := parseImports("internal/client/a_test.go", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		want := []importEdge{{"internal/client/a_test.go", expectedModule + "/internal/op"}, {"internal/client/a_test.go", "fmt"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
	for _, tc := range []struct {
		data  string
		lines int
	}{{"", 0}, {"a", 1}, {"a\n", 1}, {"a\nb", 2}, {"a\r\nb\r\n", 2}, {"\n\n", 2}} {
		t.Run("physical lines "+lineLabel(tc.data), func(t *testing.T) {
			if got := physicalLines([]byte(tc.data)); got != tc.lines {
				t.Fatalf("got %d, want %d", got, tc.lines)
			}
		})
	}
	for _, tc := range []struct {
		file       string
		production bool
	}{
		{"web/src/components/modules/a.tsx", true},
		{"web/src/api/endpoints/a.ts", true},
		{"web/src/components/modules/a.test.tsx", false},
		{"web/src/components/modules/a.spec.ts", false},
		{"web/src/components/modules/__tests__/a.ts", false},
		{"__tests__/a.tsx", false},
		{"web/src/components/modules/__tests__ish/a.ts", true},
		{"web/src/components/modules/channel-test-dialog.tsx", true},
		{"web/src/components/modules/a.js", false},
	} {
		t.Run(tc.file, func(t *testing.T) {
			if got := productionTS(tc.file); got != tc.production {
				t.Fatalf("production=%v, want %v", got, tc.production)
			}
		})
	}
}

func lineLabel(s string) string {
	return strings.NewReplacer("\r", "CR", "\n", "LF").Replace(s)
}

func TestModuleIdentity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  string
		valid bool
	}{
		{"expected", "module " + expectedModule + "\n\ngo 1.26.10\n", true},
		{"quoted", "module \"" + expectedModule + "\" // comment\n", true},
		{"wrong module", "module " + expectedModule + "-other\n", false},
		{"missing module", "// module " + expectedModule + "\n", false},
		{"duplicate module", "module " + expectedModule + "\nmodule " + expectedModule, false},
		{"extra token", "module " + expectedModule + " extra", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkModule([]byte(tc.data)); (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}
