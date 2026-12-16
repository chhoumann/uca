package detect

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestBunDirsAndPackagesFast(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script PATH fixtures are POSIX-only")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	globalDir := filepath.Join(root, "install", "global")
	for _, d := range []string{binDir, globalDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "bun"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")
	t.Setenv("BUN_INSTALL_GLOBAL_DIR", "")

	gotBin, gotGlobal := bunDirsFast()
	if gotBin != binDir || gotGlobal != globalDir {
		t.Fatalf("bunDirsFast = %q,%q want %q,%q", gotBin, gotGlobal, binDir, globalDir)
	}

	// Empty global dir (no package.json, no node_modules) -> empty map, no CLI fallback.
	if pkgs := bunPackagesFast(gotGlobal); pkgs == nil || len(pkgs) != 0 {
		t.Fatalf("empty global dir packages = %#v, want empty non-nil map", pkgs)
	}

	// package.json dependencies are parsed directly.
	manifest := `{"dependencies":{"@openai/codex":"^0.178.0","opencode-ai":"1.0.0"}}`
	if err := os.WriteFile(filepath.Join(globalDir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"@openai/codex": true, "opencode-ai": true}
	if pkgs := bunPackagesFast(gotGlobal); !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("bunPackagesFast = %#v, want %#v", pkgs, want)
	}

	// Explicit BUN_INSTALL_BIN disables the fast path so bun itself answers.
	t.Setenv("BUN_INSTALL_BIN", "/custom/bin")
	if b, g := bunDirsFast(); b != "" || g != "" {
		t.Fatalf("BUN_INSTALL_BIN should fall back to CLI, got %q,%q", b, g)
	}
	t.Setenv("BUN_INSTALL_BIN", "")

	// Custom bunfig.toml globalBinDir disables the fast path.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".bunfig.toml"), []byte("[install]\nglobalBinDir = \"/custom\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, g := bunDirsFast(); b != "" || g != "" {
		t.Fatalf("custom bunfig.toml should fall back to CLI, got %q,%q", b, g)
	}
}
