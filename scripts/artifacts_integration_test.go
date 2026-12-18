//go:build integration

package scripts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrationCandidateArtifacts(t *testing.T) {
	// Arrange. Prepare from development manifests or use the release proxy verbatim.
	root := repoRoot(t)
	proxy := candidateProxy(t, root, candidateVersion)
	env := consumerEnvironment(t, proxy)
	// Act / Assert.
	consumeMapping(t, env, candidateVersion)
}

func TestIntegrationRunnableExamples(t *testing.T) {
	// Arrange. Separate checkout check, in addition to both archived inventories.
	root := repoRoot(t)
	// Act / Assert.
	runExamples(t, root, nil, "./examples/...")
}

func candidateProxy(t *testing.T, root, version string) string {
	t.Helper()
	nested := manifestFor(t, filepath.Join(root, "middleware/grpc/go.mod"))
	if len(nested.Replace) == 0 {
		// A release checkout must use the artifacts already built by release.sh.
		proxy, _, _ := strings.Cut(os.Getenv("GOPROXY"), ",")
		if !strings.HasPrefix(proxy, "file://") {
			t.Fatal("missing prepared file proxy")
		}
		return proxy
	}
	state := t.TempDir()
	source := sourceCandidate(t, root, version)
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
	return proxy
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
