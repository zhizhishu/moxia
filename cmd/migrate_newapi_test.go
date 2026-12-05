package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

func TestMigrateNewAPITargetDSNDefault(t *testing.T) {
	flag := migrateNewAPICmd.Flags().Lookup("target-dsn")
	if flag == nil {
		t.Fatal("--target-dsn is not registered")
	}
	if flag.DefValue != "data/data.db" {
		t.Fatalf("--target-dsn default = %q, want data/data.db", flag.DefValue)
	}
	if migrateNewAPIFlags.targetDSN != "data/data.db" {
		t.Fatalf("bound target DSN = %q, want data/data.db", migrateNewAPIFlags.targetDSN)
	}
}

func TestMigrateNewAPITargetDSNExplicitOverride(t *testing.T) {
	flag := migrateNewAPICmd.Flags().Lookup("target-dsn")
	if flag == nil {
		t.Fatal("--target-dsn is not registered")
	}
	savedFlags := migrateNewAPIFlags
	t.Cleanup(func() { migrateNewAPIFlags = savedFlags })
	// Reuse the production flag binding without changing the command's parser state.
	explicitFlag := *flag
	explicitFlag.Changed = false
	flags := pflag.NewFlagSet("migrate-newapi-test", pflag.ContinueOnError)
	flags.AddFlag(&explicitFlag)

	want := filepath.Join(t.TempDir(), "custom.db")
	if err := flags.Parse([]string{"--target-dsn", want}); err != nil {
		t.Fatalf("parse explicit --target-dsn: %v", err)
	}
	if migrateNewAPIFlags.targetDSN != want || explicitFlag.Value.String() != want || !explicitFlag.Changed {
		t.Fatalf("explicit --target-dsn not applied: bound=%q flag=%q changed=%t", migrateNewAPIFlags.targetDSN, explicitFlag.Value.String(), explicitFlag.Changed)
	}
}

func TestMigrateNewAPITargetHelpRequiresExplicitConfiguration(t *testing.T) {
	if migrateNewAPICmd.PreRun != nil || migrateNewAPICmd.PreRunE != nil ||
		migrateNewAPICmd.PersistentPreRun != nil || migrateNewAPICmd.PersistentPreRunE != nil {
		t.Fatal("migration must not inherit a service configuration loading hook")
	}
	if rootCmd.PreRun != nil || rootCmd.PreRunE != nil ||
		rootCmd.PersistentPreRun != nil || rootCmd.PersistentPreRunE != nil {
		t.Fatal("root must not inject service configuration loading hooks")
	}
	flag := migrateNewAPICmd.Flags().Lookup("target-dsn")
	if flag == nil {
		t.Fatal("--target-dsn is not registered")
	}
	for name, text := range map[string]string{
		"long help": migrateNewAPICmd.Long,
		"flag help": flag.Usage,
	} {
		text = strings.ToLower(strings.Join(strings.Fields(text), " "))
		for _, want := range []string{
			"does not load service configuration or environment variables",
			"custom configuration", "environment-variable overrides", "mysql/postgresql",
			"explicitly pass both --target-type and --target-dsn",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s missing %q", name, want)
			}
		}
	}
}
