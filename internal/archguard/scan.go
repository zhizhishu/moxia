package archguard

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// repositoryRoot uses the nearest go.mod, never silently crossing a different
// module. It works from the package directory or any descendant of this checkout.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("working directory: %w", err)
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			if err := checkModule(data); err != nil {
				return "", fmt.Errorf("%s/go.mod: %w", dir, err)
			}
			return dir, nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("read %s/go.mod: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s module found", expectedModule)
		}
		dir = parent
	}
}

func checkModule(data []byte) error {
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "module" {
			continue
		}
		if found || len(fields) < 2 || (len(fields) > 2 && !strings.HasPrefix(fields[2], "//")) {
			return fmt.Errorf("invalid or duplicate module directive")
		}
		name := fields[1]
		if strings.HasPrefix(name, "\"") || strings.HasPrefix(name, "`") {
			var err error
			name, err = strconv.Unquote(name)
			if err != nil {
				return fmt.Errorf("module name: %w", err)
			}
		}
		if name != expectedModule {
			return fmt.Errorf("expected module %s, got %s", expectedModule, name)
		}
		found = true
	}
	if !found {
		return fmt.Errorf("missing module directive")
	}
	return nil
}

// walkFiles validates each scan root and propagates all traversal/info errors.
// Symlinks and special files are rejected rather than silently omitted.
func walkFiles(root, relative string, visit func(string, string) error) error {
	start := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(start)
	if err != nil {
		return fmt.Errorf("scan root %s: %w", relative, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("scan root %s is not a directory", relative)
	}
	return filepath.WalkDir(start, func(file string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", file, walkErr)
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", file, err)
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported non-regular scan entry: %s", file)
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return fmt.Errorf("relative path %s: %w", file, err)
		}
		return visit(file, filepath.ToSlash(rel))
	})
}

func parseImports(file string, data []byte) ([]importEdge, error) {
	// Parse the entire file, including function bodies, regardless of build tags.
	parsed, err := parser.ParseFile(token.NewFileSet(), file, data, parser.AllErrors)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var edges []importEdge
	for _, imp := range parsed.Imports {
		value, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("import in %s: %w", file, err)
		}
		edges = append(edges, importEdge{file: file, path: value})
	}
	return edges, nil
}

func physicalLines(data []byte) int {
	lines := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	return lines
}

func productionTS(file string) bool {
	if within(file, "__tests__") || strings.Contains(file, "/__tests__/") {
		return false
	}
	ext := filepath.Ext(file)
	if ext != ".ts" && ext != ".tsx" {
		return false
	}
	stem := strings.TrimSuffix(file, ext)
	return !strings.HasSuffix(stem, ".test") && !strings.HasSuffix(stem, ".spec")
}

func scanSources(root string) ([]importEdge, map[string]int, error) {
	var edges []importEdge
	sizes := make(map[string]int)
	for _, relative := range []string{"internal", "cmd", "web/src/components/modules", "web/src/api/endpoints"} {
		count := 0
		goRoot := relative == "internal" || relative == "cmd"
		err := walkFiles(root, relative, func(file, rel string) error {
			if goRoot {
				if !strings.HasSuffix(rel, ".go") || (relative == "cmd" && strings.HasSuffix(rel, "_test.go")) {
					return nil
				}
			} else if !productionTS(rel) {
				return nil
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("read %s: %w", rel, err)
			}
			count++
			if goRoot {
				imports, err := parseImports(rel, data)
				if err != nil {
					return err
				}
				if relative == "internal" {
					edges = append(edges, imports...)
				}
				if strings.HasSuffix(rel, "_test.go") {
					return nil
				}
			}
			sizes[rel] = physicalLines(data)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		if count == 0 {
			return nil, nil, fmt.Errorf("no eligible source files in %s", relative)
		}
	}
	return edges, sizes, nil
}

func scanMigrations(root string) ([]string, error) {
	const relative = "internal/db/migrate"
	var names []string
	err := walkFiles(root, relative, func(file, rel string) error {
		if !strings.HasSuffix(rel, ".go") {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if _, err := parseImports(rel, data); err != nil {
			return err
		}
		// Nested Go files also count as additions; they cannot hide in a subdir.
		names = append(names, strings.TrimPrefix(rel, relative+"/"))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no Go migrations in %s", relative)
	}
	sort.Strings(names)
	return names, nil
}
