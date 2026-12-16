package detect

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Bun stores global binaries under <root>/bin and global packages under
// <root>/install/global/package.json (with <root> defaulting to $BUN_INSTALL
// or ~/.bun). Reading these directly avoids spawning `bun pm bin -g` and
// `bun pm ls -g`. Any custom bunfig/env override or ambiguous layout falls
// back to the bun CLI.

func bunDirsFast() (binDir, globalDir string) {
	if strings.TrimSpace(os.Getenv("BUN_INSTALL_BIN")) != "" || strings.TrimSpace(os.Getenv("BUN_INSTALL_GLOBAL_DIR")) != "" {
		return "", ""
	}
	if bunfigCustomizesGlobal() {
		return "", ""
	}
	bunPath, err := exec.LookPath("bun")
	if err != nil {
		return "", ""
	}
	// First check the install root containing the resolved PATH binary
	// (e.g. ~/.bun/bin/bun -> ~/.bun).
	bunBin := filepath.Dir(bunPath)
	if filepath.Base(bunBin) == "bin" {
		root := filepath.Dir(bunBin)
		gdir := filepath.Join(root, "install", "global")
		if dirExists(gdir) {
			return bunBin, gdir
		}
	}
	// Otherwise check $BUN_INSTALL or ~/.bun (e.g. Homebrew-installed bun).
	root := strings.TrimSpace(os.Getenv("BUN_INSTALL"))
	if root != "" {
		root = expandHome(root)
	} else if home, err := os.UserHomeDir(); err == nil {
		root = filepath.Join(home, ".bun")
	}
	if root == "" {
		return "", ""
	}
	bdir := filepath.Join(root, "bin")
	gdir := filepath.Join(root, "install", "global")
	if dirExists(bdir) && dirExists(gdir) {
		return bdir, gdir
	}
	return "", ""
}

func bunfigCustomizesGlobal() bool {
	paths := []string{"bunfig.toml"}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, ".bunfig.toml"))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		s := string(data)
		if strings.Contains(s, "globalBinDir") || strings.Contains(s, "globalDir") {
			return true
		}
	}
	return false
}

// bunPackagesFast reads Bun's global package.json dependencies. Returns nil
// when the state isn't confidently readable (caller falls back to `bun pm ls -g`).
func bunPackagesFast(globalDir string) map[string]bool {
	if globalDir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(globalDir, "package.json"))
	if err != nil {
		if os.IsNotExist(err) && !dirExists(filepath.Join(globalDir, "node_modules")) {
			return map[string]bool{}
		}
		return nil
	}
	var manifest struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	if json.Unmarshal(data, &manifest) != nil {
		return nil
	}
	pkgs := make(map[string]bool, len(manifest.Dependencies))
	for name := range manifest.Dependencies {
		pkgs[name] = true
	}
	return pkgs
}
