package detect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/chhoumann/uca/internal/agents"
	"github.com/chhoumann/uca/internal/agentspec"
)

func fakeEnv(t *testing.T, scripts map[string]string) *Env {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script PATH fixtures are POSIX-only")
	}
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir)
	// Keep latest-version lookups on the fake manager CLIs instead of the live
	// registry HTTP fast path, and isolate the filesystem fast paths (npmrc
	// prefix, VS Code extensions manifest, brew Cellar/taps) from host state.
	t.Setenv("UCA_NO_REGISTRY_HTTP", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("npm_config_prefix", "")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	t.Setenv("BUN_INSTALL", "")
	t.Setenv("BUN_INSTALL_BIN", "")
	t.Setenv("BUN_INSTALL_GLOBAL_DIR", "")
	t.Setenv("HOMEBREW_CELLAR", "")
	t.Setenv("HOMEBREW_REPOSITORY", "")
	return New(context.Background())
}

func TestNodeLatestVersionCaches(t *testing.T) {
	env := New(context.Background())
	env.latestCache[packageQueryKey("pkg", "")] = "9.9.9"
	if got := env.NodeLatestVersion(context.Background(), agents.KindNpm, "pkg", ""); got != "9.9.9" {
		t.Fatalf("NodeLatestVersion cached = %q, want 9.9.9", got)
	}
	if got := env.NodeLatestVersion(context.Background(), agents.KindBun, "pkg", ""); got != "9.9.9" {
		t.Fatalf("NodeLatestVersion cached (other kind) = %q, want 9.9.9", got)
	}
}

func TestNodeManagerLatestArgsUsesVersionSpec(t *testing.T) {
	betaWant := map[agents.Kind][]string{
		agents.KindNpm:  {"npm", "view", "pkg@beta", "version"},
		agents.KindPnpm: {"pnpm", "view", "pkg@beta", "version", "--silent"},
		agents.KindYarn: {"yarn", "info", "pkg@beta", "version", "--silent"},
		agents.KindBun:  {"bun", "info", "-g", "pkg@beta", "version", "--json"},
	}
	latestWant := map[agents.Kind][]string{
		agents.KindNpm:  {"npm", "view", "pkg@latest", "version"},
		agents.KindPnpm: {"pnpm", "view", "pkg@latest", "version", "--silent"},
		agents.KindYarn: {"yarn", "info", "pkg@latest", "version", "--silent"},
		agents.KindBun:  {"bun", "info", "-g", "pkg@latest", "version", "--json"},
	}
	for _, def := range nodeManagerDefs {
		if got := def.latestArgs("pkg", "beta"); !reflect.DeepEqual(got, betaWant[def.kind]) {
			t.Errorf("%s beta args = %#v, want %#v", def.kind, got, betaWant[def.kind])
		}
		if got := def.latestArgs("pkg", ""); !reflect.DeepEqual(got, latestWant[def.kind]) {
			t.Errorf("%s latest args = %#v, want %#v", def.kind, got, latestWant[def.kind])
		}
	}
}

func TestLatestVersionDispatch(t *testing.T) {
	t.Setenv("UCA_NO_REGISTRY_HTTP", "")
	env := New(context.Background())

	for _, m := range []agents.Kind{agents.KindNative, agents.KindPip, agents.KindUv, "unknown"} {
		if got := (agentspec.Resolved{Method: m, Pkg: "pkg", Version: "beta"}).Latest(context.Background(), env); got != "" {
			t.Fatalf("LatestVersion(%q) = %q, want empty", m, got)
		}
	}

	env.latestCache[packageQueryKey("pkg", "beta")] = "9.9.9"
	if got := (agentspec.Resolved{Method: agents.KindNpm, Pkg: "pkg", Version: "beta"}).Latest(context.Background(), env); got != "9.9.9" {
		t.Fatalf("LatestVersion(npm) = %q, want 9.9.9", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"results":[{"extensions":[{"versions":[{"version":"4.0.7","properties":[]}]}]}]}`))
	}))
	defer srv.Close()
	old := marketplaceURL
	marketplaceURL = srv.URL
	defer func() { marketplaceURL = old }()
	if got := (agentspec.Resolved{Method: agents.KindVSCode, Pkg: "pub.ext", Version: "ignored"}).Latest(context.Background(), env); got != "4.0.7" {
		t.Fatalf("LatestVersion(vscode) = %q, want 4.0.7", got)
	}
}

func TestPipHasNormalizesNames(t *testing.T) {
	// pip canonicalizes names (case-insensitive, "_"->"-"); detection must match.
	env := fakeEnv(t, map[string]string{
		"python3": "#!/bin/sh\nif [ \"$3\" = \"list\" ]; then echo \"Aider_Chat==1.0.0\"; exit 0; fi\nexit 1\n",
	})
	if ok, _ := env.PipHas("aider-chat"); !ok {
		t.Fatal("PipHas(aider-chat) = false, want true (name normalization)")
	}
}

func TestNodeManagerForBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping PATH-based binary detection test on windows")
	}
	dir := t.TempDir()
	binName := "fakecli"
	if err := os.WriteFile(filepath.Join(dir, binName), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	t.Setenv("PATH", dir)

	env := New(context.Background())
	env.node[agents.KindNpm] = &nodeManager{binDir: func() (string, error) { return dir, nil }}

	if got, _ := env.NodeManagerForBinary(binName); got != agents.KindNpm {
		t.Fatalf("NodeManagerForBinary() = %q, want %q", got, agents.KindNpm)
	}
}

func TestNodeManagerForBinarySymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping symlink detection test on windows")
	}
	binDir := t.TempDir()
	targetDir := t.TempDir()
	binName := "fakecli"
	targetPath := filepath.Join(targetDir, binName)
	if err := os.WriteFile(targetPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write target binary: %v", err)
	}
	if err := os.Symlink(targetPath, filepath.Join(binDir, binName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	t.Setenv("PATH", binDir)

	env := New(context.Background())
	env.node[agents.KindNpm] = &nodeManager{binDir: func() (string, error) { return targetDir, nil }}

	if got, _ := env.NodeManagerForBinary(binName); got != agents.KindNpm {
		t.Fatalf("NodeManagerForBinary() = %q, want %q", got, agents.KindNpm)
	}
}

func TestParsePackageFromToken(t *testing.T) {
	tests := []struct {
		token string
		want  string
	}{
		{token: "\"@google/gemini-cli@1.2.3\"", want: "@google/gemini-cli"},
		{token: "opencode-ai@0.1.0", want: "opencode-ai"},
		{token: "nope", want: ""},
		{token: "@scope/nover@", want: ""},
	}
	for _, tt := range tests {
		if got := parsePackageFromToken(tt.token); got != tt.want {
			t.Fatalf("parsePackageFromToken(%q) = %q, want %q", tt.token, got, tt.want)
		}
	}
}

func TestDetectionAfterLongLine(t *testing.T) {
	const banner = "#!/bin/sh\nprintf '%070000d\\n' 0\n"
	env := fakeEnv(t, map[string]string{
		"yarn":    banner + "echo 'target@1.2.3'",
		"uv":      banner + "echo 'target v1.2.3'",
		"brew":    banner + "echo 'target 1.2.3'",
		"python3": banner + "echo 'target==1.2.3'",
		"code":    banner + "echo 'pub.target@1.2.3'",
	})
	for manager, has := range map[string]func(string) (bool, error){
		"yarn": func(pkg string) (bool, error) { return env.NodeManagerHasPackage(agents.KindYarn, pkg) },
		"uv":   env.UvHas,
		"brew": env.BrewHas,
		"pip":  env.PipHas,
		"code": func(pkg string) (bool, error) { return env.VscodeHas("pub." + pkg) },
	} {
		if found, err := has("target"); !found || err != nil {
			t.Errorf("%s stopped detecting packages after a long line", manager)
		}
	}
}

func TestVscodeCaseInsensitiveAndRefresh(t *testing.T) {
	verFile := filepath.Join(t.TempDir(), "ver")
	if err := os.WriteFile(verFile, []byte("1.0.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := fakeEnv(t, map[string]string{
		"code": "#!/bin/sh\nread v < '" + verFile + "'\necho \"rooveterinaryinc.roo-cline@$v\"\n",
	})
	if ok, _ := env.VscodeHas("RooVeterinaryInc.roo-cline"); !ok {
		t.Fatal("VscodeHas did not match mixed-case extension ID against lowercase output")
	}
	if got := env.VscodeVersion("RooVeterinaryInc.roo-cline"); got != "1.0.0" {
		t.Fatalf("VscodeVersion before = %q, want 1.0.0", got)
	}
	if err := os.WriteFile(verFile, []byte("2.0.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.RefreshCodeExtensions()
	if got := env.VscodeVersion("RooVeterinaryInc.roo-cline"); got != "2.0.0" {
		t.Fatalf("VscodeVersion after refresh = %q, want 2.0.0", got)
	}
}

func TestUvHasNormalizesNamesAndIgnoresBinLines(t *testing.T) {
	env := fakeEnv(t, map[string]string{
		"uv": "#!/bin/sh\necho 'Aider_Chat v0.82.0'\necho '- aider'\n",
	})
	if ok, _ := env.UvHas("aider-chat"); !ok {
		t.Fatal("UvHas(aider-chat) = false, want true (PEP 503 normalization)")
	}
	if ok, _ := env.UvHas("-"); ok {
		t.Fatal("UvHas(-) = true, bullet lines should be ignored")
	}
}

func TestLastNonEmptyLineSkipsBanners(t *testing.T) {
	out := "warning: something\r\n/home/user/.yarn/bin\n\n"
	if got := lastNonEmptyLine(out); got != "/home/user/.yarn/bin" {
		t.Fatalf("lastNonEmptyLine = %q, want /home/user/.yarn/bin", got)
	}
}

func TestDetectCancellationSurfacesSeparatelyFromMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script PATH fixtures are POSIX-only")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent"), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("UCA_NO_REGISTRY_HTTP", "1")
	t.Setenv("HOME", t.TempDir())

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	env := New(ctx)

	agent := agents.Agent{
		Name:   "cursor",
		Binary: "cursor-agent",
		Strategies: []agents.UpdateStrategy{{
			Kind:         agents.KindNative,
			Binary:       "agent",
			Command:      []string{"agent", "update"},
			HelpContains: "Cursor Agent",
		}},
	}
	start := time.Now()
	resolved := agentspec.Resolve(agent, env)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Resolve did not stop promptly on cancellation: took %s", elapsed)
	}
	if env.Err() != context.Canceled {
		t.Fatalf("env.Err() = %v, want context.Canceled", env.Err())
	}
	if resolved.Cmd != nil || resolved.Reason != agents.ReasonCanceled {
		t.Fatalf("resolved = %#v, want nil Cmd and Reason=%q (not missing)", resolved, agents.ReasonCanceled)
	}
}
