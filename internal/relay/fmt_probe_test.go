package relay

import (
	"fmt"
	"go/format"
	"os"
	"strings"
	"testing"
)

func TestFmtProbeNeverResponsesTest(t *testing.T) {
	raw, err := os.ReadFile("never_responses_passthrough_test.go")
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := format.Source(raw)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == string(formatted) {
		t.Log("FMT_CLEAN")
		return
	}
	oldLines := strings.Split(string(raw), "\n")
	newLines := strings.Split(string(formatted), "\n")
	var diffs []string
	for i := 0; i < len(oldLines) || i < len(newLines); i++ {
		var a, b string
		if i < len(oldLines) {
			a = oldLines[i]
		}
		if i < len(newLines) {
			b = newLines[i]
		}
		if a != b {
			diffs = append(diffs, fmt.Sprintf("line %d:\nold=%q\nnew=%q", i+1, a, b))
			if len(diffs) >= 20 {
				break
			}
		}
	}
	t.Fatalf("FMT_DIFFS\n%s", strings.Join(diffs, "\n"))
}
