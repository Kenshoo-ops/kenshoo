package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--version"}, &out, &errOut); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if strings.TrimSpace(out.String()) != version {
		t.Errorf("output = %q, want %q", out.String(), version)
	}
}

func TestRunMissingConfig(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"--config", filepath.Join(t.TempDir(), "nope.yaml")}, &out, &errOut)
	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}

func TestRunValidateExampleConfig(t *testing.T) {
	var out, errOut bytes.Buffer
	path := filepath.Join("..", "..", "examples", "kenshoo.example.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("example config not found: %v", err)
	}
	if code := run([]string{"--config", path, "--validate"}, &out, &errOut); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, errOut.String())
	}
}

// Asking for help is not a usage error: scripts and CI read exit 2 as a failure.
func TestHelpExitsZero(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		prefix      []string
	}{
		{"kenshoo", "Usage of kenshoo:", nil},
		{"doctor", "Usage of kenshoo doctor:", []string{"doctor"}},
		{"history", "Usage of kenshoo history:", []string{"history"}},
	} {
		for _, help := range []string{"-h", "--help"} {
			t.Run(c.name+" "+help, func(t *testing.T) {
				d := testDeps(func(context.Context, config.Storage) (storage.Store, error) {
					t.Error("help must not build a store")
					return nil, nil
				})
				d.provision = func(context.Context, string) (database, error) {
					t.Error("help must not provision a database")
					return nil, nil
				}
				d.newResults = func(context.Context, config.Storage, string, string) (storage.ResultsStore, error) {
					t.Error("help must not open the results store")
					return nil, nil
				}
				var out, errOut bytes.Buffer
				args := append(append([]string{}, c.prefix...), help)
				if code := runWith(context.Background(), args, &out, &errOut, d); code != 0 {
					t.Errorf("exit = %d, want 0", code)
				}
				if out.Len() != 0 {
					t.Errorf("stdout = %q, want nothing", out.String())
				}
				if !strings.Contains(errOut.String(), c.usage) {
					t.Errorf("stderr = %q, want it to contain %q", errOut.String(), c.usage)
				}
			})
		}
	}
}
