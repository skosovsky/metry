//go:build integration || live

package scripts_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

const (
	libraryPath      = "github.com/skosovsky/metry"
	publishedVersion = "v0.10.2"
	candidateVersion = "v0.11.0"
)

func ownModule(path string) bool {
	return path == libraryPath || strings.HasPrefix(path, libraryPath+"/")
}

func sourceCandidate(t *testing.T, root, version string) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "source")
	// Copy package inputs, including new Go tests, excluding hidden trees and non-package file types.
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		if entry.IsDir() {
			if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" || entry.Name() == "bin" ||
				entry.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".mod", ".sum", ".json", ".yaml", ".txt", ".md", ".py", ".sh", ".sql":
		default:
			if entry.Name() != "LICENSE" {
				return nil
			}
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		write(t, filepath.Join(target, relative), read(t, path))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(target, "Makefile"), read(t, filepath.Join(root, "Makefile")))
	for dir := range strings.FieldsSeq(command(t, target, nil, "make", "--no-print-directory", "-s", "modules")) {
		path := filepath.Join(target, dir, "go.mod")
		manifest, parseErr := modfile.Parse(path, read(t, path), nil)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		for _, requirement := range manifest.Require {
			if ownModule(requirement.Mod.Path) {
				if err := manifest.AddRequire(requirement.Mod.Path, version); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, replacement := range append([]*modfile.Replace(nil), manifest.Replace...) {
			if ownModule(replacement.Old.Path) {
				if err := manifest.DropReplace(replacement.Old.Path, replacement.Old.Version); err != nil {
					t.Fatal(err)
				}
			}
		}
		data, formatErr := manifest.Format()
		if formatErr != nil {
			t.Fatal(formatErr)
		}
		write(t, path, data)
	}
	return target
}

func manifestFor(t *testing.T, path string) *modfile.File {
	t.Helper()
	m, err := modfile.Parse(path, read(t, path), nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func modulePaths() []string {
	return []string{libraryPath, libraryPath + "/integration/otlp", libraryPath + "/middleware/grpc"}
}

func fileProxy(dir string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
}

// The Go proxy chain accepts both delimiters. Never let a failed local
// lookup for an unpublished module fall through to any later source.
func candidateSource(t *testing.T, sources string) string {
	t.Helper()
	if n := strings.IndexAny(sources, ",|"); n >= 0 {
		sources = sources[:n]
	}
	first := strings.TrimSpace(sources)
	if !strings.HasPrefix(first, "file:///") {
		t.Fatal("local candidate proxy required")
	}
	return first
}

func consumerEnvironment(t *testing.T, proxy string) []string {
	t.Helper()
	sources := cachedProxy(t) + ",https://proxy.golang.org"
	exceptions := "none"
	if proxy != "" {
		sources = proxy + "," + sources
		exceptions = libraryPath
	}
	return []string{"GOENV=off", "GOFLAGS=-modcacherw", "GOWORK=off", "GOPRIVATE=", "GONOPROXY=none",
		"GOPATH=" + filepath.Join(t.TempDir(), "gopath"), "GOMODCACHE=" + filepath.Join(t.TempDir(), "modcache"),
		"GOPROXY=" + sources, "GOSUMDB=sum.golang.org", "GONOSUMDB=" + exceptions}
}

func verifyGraph(t *testing.T, dir string, env []string, version string) {
	t.Helper()
	graph := command(t, dir, env, "go", "list", "-mod=readonly", "-m", "-json", "all")
	if err := checkGraph(graph, version); err != nil {
		t.Fatal(err)
	}
	command(t, dir, env, "go", "mod", "verify")
	verifyRequirements(t, dir, env, version)
}

func verifyRequirements(t *testing.T, dir string, env []string, version string) {
	t.Helper()
	manifest := manifestFor(t, filepath.Join(dir, "go.mod"))
	if len(manifest.Replace) > 0 {
		t.Fatal("consumer replacement")
	}
	sums := strings.Split(string(read(t, filepath.Join(dir, "go.sum"))), "\n")
	for _, path := range modulePaths() {
		if !slices.ContainsFunc(
			manifest.Require,
			func(r *modfile.Require) bool { return r.Mod.Path == path && r.Mod.Version == version },
		) {
			t.Fatal("missing exact requirement", path, version)
		}
		var m struct {
			Sum      string `json:"Sum"`
			GoModSum string `json:"GoModSum"`
		}
		if err := json.Unmarshal([]byte(command(t, dir, env, "go", "mod", "download", "-json", path)), &m); err != nil {
			t.Fatal(err)
		}
		prefix := path + " " + version
		if !slices.Contains(sums, prefix+" "+m.Sum) || !slices.Contains(sums, prefix+"/go.mod "+m.GoModSum) {
			t.Fatal("consumer checksum mismatch", path)
		}
	}
}

func runConsumerTests(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	argv := append([]string{"go", "test", "-race", "-count=1", "-json"}, args...)
	decoder := json.NewDecoder(strings.NewReader(command(t, dir, env, argv...)))
	passed := 0
	for decoder.More() {
		var event struct {
			Test   string `json:"Test"`
			Action string `json:"Action"`
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		if event.Test == "" {
			continue
		}
		switch event.Action {
		case "skip":
			t.Fatal("consumer skipped", event.Test)
		case "pass":
			if !strings.Contains(event.Test, "/") {
				passed++
			}
		}
	}
	if passed == 0 {
		t.Fatal("no consumer tests", args)
	}
	t.Log(args, passed, "passed, 0 skipped")
}

func checkGraph(graph, version string) error {
	paths := modulePaths()
	decoder := json.NewDecoder(strings.NewReader(graph))
	seen := map[string]bool{}
	for decoder.More() {
		var dependency struct {
			Path    string `json:"Path"`
			Version string `json:"Version"`
			Replace any    `json:"Replace"`
		}
		if err := decoder.Decode(&dependency); err != nil {
			return err
		}
		if dependency.Replace != nil {
			return fmt.Errorf("replacement in consumer graph: %+v", dependency)
		}
		if ownModule(dependency.Path) {
			if !slices.Contains(paths, dependency.Path) || dependency.Version != version || seen[dependency.Path] ||
				dependency.Version == "v0.0.0" {
				return fmt.Errorf("wrong resolved dependency: %+v", dependency)
			}
			seen[dependency.Path] = true
		}
	}
	if len(seen) != len(paths) {
		return errors.New("missing candidate modules")
	}
	return nil
}

func consumeMapping(t *testing.T, env []string, version, source string) {
	paths := modulePaths()
	t.Helper()
	dir := t.TempDir()
	command(t, dir, env, "go", "mod", "init", "consumer.invalid/observation-mapping")
	for _, path := range paths {
		command(t, dir, env, "go", "mod", "edit", "-require="+path+"@"+version)
	}
	root := downloadProfile(t, dir, env, version, source)
	entries, err := filepath.Glob(filepath.Join(root, "examples/observation_mapping/*.go"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("mapping fixtures: %v", err)
	}
	for _, path := range entries {
		write(t, filepath.Join(dir, filepath.Base(path)), read(t, path))
	}
	command(t, dir, env, "go", "mod", "tidy")
	// Retain test-only nested modules in the graph after tidy.
	for _, path := range paths {
		command(t, dir, env, "go", "mod", "edit", "-require="+path+"@"+version)
	}
	command(t, dir, env, "go", "mod", "download", "all")
	verifyGraph(t, dir, env, version)
	runExamples(t, dir, env, libraryPath+"/examples/...")
	runQuickStart(t, dir, root, env)
	runConsumerTests(t, dir, env, "./...")
	command(t, dir, env, "go", "run", ".")
	for _, path := range paths {
		// Compile every public package without recursively executing infrastructure tests.
		command(t, dir, env, "go", "test", "-mod=mod", "-run=^$", path+"/...")
		if path != libraryPath {
			runConsumerTests(t, dir, env, "-mod=mod", "-tags=integration", "-run=^TestIntegration", path+"/...")
		}
	}
	verifyGraph(t, dir, env, version)
}

// Reuse downloaded ZIPs as an optional mirror; consumers still use a fresh module
// cache and Go checksum verification. Missing artifacts fall back to the public proxy.
func cachedProxy(t *testing.T) string {
	t.Helper()
	cache := command(t, repoRoot(t), nil, "go", "env", "GOMODCACHE")
	return fileProxy(filepath.Join(cache, "cache/download"))
}

func downloadProfile(t *testing.T, dir string, env []string, version, source string) string {
	t.Helper()
	local := append([]string(nil), env...)
	if version != publishedVersion {
		for _, v := range env {
			if sources, ok := strings.CutPrefix(v, "GOPROXY="); ok {
				local = append(local, "GOPROXY="+candidateSource(t, sources))
			}
		}
	}
	var root string
	for _, path := range modulePaths() {
		var m struct {
			Dir      string `json:"Dir"`
			GoMod    string `json:"GoMod"`
			Sum      string `json:"Sum"`
			GoModSum string `json:"GoModSum"`
		}
		data := command(t, dir, local, "go", "mod", "download", "-json", path+"@"+version)
		if err := json.Unmarshal([]byte(data), &m); err != nil {
			t.Fatal(err)
		}
		if m.Sum == "" || m.GoModSum == "" || !bytes.Equal(read(t, m.GoMod), read(t, filepath.Join(m.Dir, "go.mod"))) {
			t.Fatal("missing checksums or manifest mismatch", path)
		}
		validateArchive(t, path, version, m.Dir, source)
		t.Log(path, version, m.Sum, m.GoModSum)
		if path == libraryPath {
			root = m.Dir
		}
	}
	return root
}

func validateArchive(t *testing.T, path, version, base, source string) {
	t.Helper()
	manifest := manifestFor(t, filepath.Join(base, "go.mod"))
	if manifest.Module.Mod.Path != path || len(manifest.Replace) > 0 {
		t.Fatal("invalid archive manifest", path)
	}
	hasRoot := path == libraryPath
	for _, r := range manifest.Require {
		if !ownModule(r.Mod.Path) {
			continue
		}
		if r.Mod.Version != version {
			t.Fatal("unexpected internal version", r.Mod)
		}
		if r.Mod.Path == libraryPath {
			hasRoot = true
		}
	}
	if !hasRoot {
		t.Fatal("missing root dependency", path)
	}
	if version != publishedVersion {
		moduleDir := filepath.Join(source, strings.TrimPrefix(path, libraryPath))
		for _, file := range []string{"go.mod", "go.sum"} {
			if !bytes.Equal(read(t, filepath.Join(moduleDir, file)), read(t, filepath.Join(base, file))) {
				t.Fatal("candidate metadata changed", path, file)
			}
		}
	}
}

func runExamples(t *testing.T, dir string, env []string, pattern string) {
	t.Helper()
	packages := strings.Fields(
		command(
			t,
			dir,
			env,
			"go",
			"list",
			"-mod=readonly",
			"-f",
			`{{if eq .Name "main"}}{{.ImportPath}}{{end}}`,
			pattern,
		),
	)
	if len(packages) == 0 {
		t.Fatal("no executable examples discovered")
	}
	for _, path := range packages {
		t.Run(path, func(t *testing.T) { command(t, dir, env, "go", "run", "-mod=readonly", path) })
	}
}

func runQuickStart(t *testing.T, dir, root string, env []string) {
	t.Helper()
	_, section, ok := strings.Cut(string(read(t, filepath.Join(root, "README.md"))), "## Quick start")
	if !ok {
		t.Fatal("missing quick start")
	}
	_, body, _ := strings.Cut(section, "```go")
	code, _, ok := strings.Cut(body, "```")
	if !ok {
		t.Fatal("missing setup example")
	}
	write(t, filepath.Join(dir, "quick", "main.go"), []byte(code+`
func main(){
 ctx:=context.Background()
 provider, recorder, err:=setup(ctx)
 if err!=nil{panic(err)}
 if recorder==nil{panic("nil recorder")}
 if err=provider.Shutdown(ctx);err!=nil{panic(err)}
}
`))
	command(t, dir, env, "go", "run", "-mod=readonly", "./quick")
}
