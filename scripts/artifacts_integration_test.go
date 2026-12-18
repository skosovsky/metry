//go:build integration

package scripts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/semver"
)

func TestIntegrationCandidateArtifacts(t *testing.T) {
	// Arrange. Prepare from development manifests or use the release proxy verbatim.
	root := repoRoot(t)
	version := profileVersion(t, root)
	proxy, source := candidateProxy(t, root, version)
	env := consumerEnvironment(t, proxy)
	// Act / Assert.
	consumeMapping(t, env, version, source)
}

func TestIntegrationRunnableExamples(t *testing.T) {
	// Arrange. Separate checkout check, in addition to both archived inventories.
	root := repoRoot(t)
	// Act / Assert.
	runExamples(t, root, nil, "./examples/...")
}

func candidateProxy(t *testing.T, root, version string) (string, string) {
	t.Helper()
	nested := manifestFor(t, filepath.Join(root, "middleware/grpc/go.mod"))
	var source string
	switch {
	case len(nested.Replace) > 0:
		source = sourceCandidate(t, root, version)
	case strings.HasPrefix(strings.TrimSpace(os.Getenv("GOPROXY")), "file:"):
		// The release script supplies its exact proxy. Never regenerate missing ZIPs.
		return candidateSource(t, os.Getenv("GOPROXY")), root
	default:
		// Tag CI has no private release state. Restore the pinned metadata.
		source = taggedSource(t, root)
	}
	state := t.TempDir()
	dirs := strings.Fields(command(t, source, nil, "make", "--no-print-directory", "-s", "modules"))
	var paths []string
	for _, dir := range dirs {
		paths = append(paths, manifestFor(t, filepath.Join(source, dir, "go.mod")).Module.Mod.Path)
	}
	write(t, filepath.Join(state, "modules"), []byte(strings.Join(dirs, "\n")+"\n"))
	write(t, filepath.Join(state, "module-paths"), []byte(strings.Join(paths, "\n")+"\n"))
	write(t, filepath.Join(state, "version"), []byte(version+"\n"))
	proxy := fileProxy(filepath.Join(state, "proxy"))
	command(t, source, consumerEnvironment(t, proxy), "python3", "scripts/candidate.py", state)
	return proxy, source
}

func TestIntegrationConsumerRejectsInvalidGraphs(t *testing.T) {
	// Arrange.
	const root = `{"Path":"github.com/skosovsky/metry","Version":"v0.11.0"}`
	const nested = `{"Path":"github.com/skosovsky/metry/integration/otlp","Version":"v0.11.0"}
 {"Path":"github.com/skosovsky/metry/middleware/grpc","Version":"v0.11.0"}`
	// Act / Assert.
	if err := checkGraph(root+nested, candidateVersion); err != nil {
		t.Fatal(err)
	}
	for _, graph := range []string{root, nested, strings.Replace(root, "v0.11.0", "v0.10.2", 1) + nested,
		root + strings.Replace(nested, "v0.11.0", "v0.0.0", 1),
		root + nested + `{"Path":"external","Replace":{"Dir":"../checkout"}}`} {
		if checkGraph(graph, candidateVersion) == nil {
			t.Fatalf("invalid graph accepted: %s", graph)
		}
	}
}

// A lower candidate does not override a transitive requirement under MVS.
func TestIntegrationRejectsDowngradedCandidate(t *testing.T) {
	// Arrange. Synthetic manifests only, isolated from every external proxy.
	const low = "v0.0.999"
	const old = "v0.10.2"
	const parent = "example.invalid/parent"
	proxy := t.TempDir()
	dir := t.TempDir()
	env := append(consumerEnvironment(t, fileProxy(proxy)), "GOPROXY="+fileProxy(proxy), "GOSUMDB=off")
	for _, path := range modulePaths() {
		for _, v := range []string{old, low} {
			write(t, filepath.Join(proxy, path, "@v", v+".mod"), []byte("module "+path+"\ngo 1.27.5\n"))
			write(
				t,
				filepath.Join(proxy, path, "@v", v+".info"),
				[]byte(`{"Version":"`+v+`","Time":"2026-01-01T00:00:00Z"}`),
			)
		}
	}
	write(
		t,
		filepath.Join(proxy, parent, "@v", "v1.0.0.mod"),
		[]byte("module "+parent+"\ngo 1.27.5\nrequire "+libraryPath+" "+old+"\n"),
	)
	write(
		t,
		filepath.Join(proxy, parent, "@v", "v1.0.0.info"),
		[]byte(`{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`),
	)
	command(t, dir, env, "go", "mod", "init", "consumer.invalid/lower")
	command(t, dir, env, "go", "mod", "edit", "-require="+parent+"@v1.0.0")
	for _, path := range modulePaths() {
		command(t, dir, env, "go", "mod", "edit", "-require="+path+"@"+low)
	}
	// Act.
	graph := command(t, dir, env, "go", "list", "-mod=mod", "-m", "-json", "all")
	// Assert.
	if !strings.Contains(graph, `"Version": "v0.10.2"`) {
		t.Fatal("old version not selected", graph)
	}
	if err := checkGraph(graph, low); err == nil || !strings.Contains(err.Error(), "wrong resolved") {
		t.Fatalf("unexpected graph result: %v", err)
	}
}

func TestIntegrationPreparedProfileVersion(t *testing.T) {
	// Arrange. A subsequent patch preparation must use its own archives.
	root := t.TempDir()
	for _, dir := range []string{"integration/otlp", "middleware/grpc"} {
		write(
			t,
			filepath.Join(root, dir, "go.mod"),
			[]byte("module "+libraryPath+"/"+dir+"\ngo 1.27.5\nrequire "+libraryPath+" v0.11.1\n"),
		)
	}
	// Act.
	version := profileVersion(t, root)
	// Assert.
	if version != "v0.11.1" {
		t.Fatal(version)
	}
}

func profileVersion(t *testing.T, root string) string {
	t.Helper()
	grpc := rootRequirement(t, root, "middleware/grpc")
	otlp := rootRequirement(t, root, "integration/otlp")
	if grpc != otlp {
		t.Fatal("inconsistent metry requirements", grpc, otlp)
	}
	if grpc == "v0.0.0" {
		return candidateVersion
	}
	return grpc
}

func rootRequirement(t *testing.T, root, dir string) string {
	t.Helper()
	m := manifestFor(t, filepath.Join(root, dir, "go.mod"))
	for _, r := range m.Require {
		if r.Mod.Path != libraryPath {
			continue
		}
		if len(m.Replace) == 1 && m.Replace[0].Old.Path == libraryPath && m.Replace[0].New.Path == "../.." &&
			r.Mod.Version == "v0.0.0" {
			return r.Mod.Version
		}
		if len(m.Replace) == 0 && semver.Compare(r.Mod.Version, candidateVersion) >= 0 {
			return r.Mod.Version
		}
	}
	t.Fatalf("invalid metry requirement in %s", dir)
	return ""
}

func TestIntegrationCandidateProxyDisallowsFallback(t *testing.T) {
	// Arrange. An empty local proxy must fail closed even on a missing file.
	root := t.TempDir()
	write(
		t,
		filepath.Join(root, "middleware/grpc/go.mod"),
		[]byte("module "+libraryPath+"/middleware/grpc\ngo 1.27.5\nrequire "+libraryPath+" v0.11.0\n"),
	)
	local := fileProxy(t.TempDir())
	for _, separator := range []string{",", "|"} {
		t.Setenv("GOPROXY", local+separator+"http://127.0.0.1:1")
		// Act.
		proxy, _ := candidateProxy(t, root, candidateVersion)
		// Assert.
		if proxy != local {
			t.Fatalf("unexpected proxy fallback: %s", proxy)
		}
	}
}

func TestIntegrationTaggedSourceIgnoresDownloadedSums(t *testing.T) {
	// Arrange. A clone of a tag has no release state. CI downloads modules first.
	root := t.TempDir()
	command(t, root, nil, "git", "init", "-q")
	pinned := []byte("pinned\n")
	write(t, filepath.Join(root, "go.sum"), pinned)
	command(t, root, nil, "git", "add", "go.sum")
	write(t, filepath.Join(root, "go.sum"), []byte("pinned\nextra\n"))
	// Act.
	source := taggedSource(t, root)
	// Assert.
	if string(read(t, filepath.Join(source, "go.sum"))) != string(pinned) {
		t.Fatal("mutable checkout used")
	}
}

func taggedSource(t *testing.T, root string) string {
	t.Helper()
	source := t.TempDir()
	command(t, root, nil, "git", "checkout-index", "--all", "--prefix="+source+string(filepath.Separator))
	return source
}
