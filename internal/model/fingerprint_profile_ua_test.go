package model

import (
	"strings"
	"testing"
)

// TestBuiltinGenericUAsTrackCherryStudio2212 pins the three built-in non-CLI UAs to
// the same CherryStudio/Chrome/Electron version tokens while keeping their distinct
// platform prefixes, and ensures none leaks a project/brand token or Go's default UA.
func TestBuiltinGenericUAsTrackCherryStudio2212(t *testing.T) {
	cases := []struct {
		name     string
		ua       string
		platform string
	}{
		{"default", DefaultGenericUA, "(X11; Linux x86_64)"},
		{"ubuntu", GenericUAUbuntu, "(X11; Ubuntu; x86_64)"},
		{"macOS", GenericUAMacOS, "(Macintosh; Intel Mac OS X 10_15_7)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, want := range []string{
				tc.platform,
				"AppleWebKit/537.36",
				"CherryStudio/2.2.12",
				"Chrome/156.0.8078.159",
				"Electron/45.8.2",
				"Safari/537.36",
			} {
				if !strings.Contains(tc.ua, want) {
					t.Fatalf("%s generic UA = %q, missing %q", tc.name, tc.ua, want)
				}
			}
			for _, forbidden := range []string{"moxia", "Moxia", "octopus", "Go-http-client"} {
				if strings.Contains(tc.ua, forbidden) {
					t.Fatalf("%s generic UA = %q, leaks %q", tc.name, tc.ua, forbidden)
				}
			}
		})
	}
	if DefaultGenericUA == GenericUAUbuntu || DefaultGenericUA == GenericUAMacOS || GenericUAUbuntu == GenericUAMacOS {
		t.Fatalf("built-in generic UAs must stay distinct: %q / %q / %q", DefaultGenericUA, GenericUAUbuntu, GenericUAMacOS)
	}
}
