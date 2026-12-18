//go:build integration

package scripts_test

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrationCandidateArtifacts(t *testing.T) {
	// Arrange: actual Go module ZIPs and prepared manifests for the current source.
	root := repoRoot(t)
	source := sourceCandidate(t, root)
	proxy := filepath.Join(t.TempDir(), "proxy")
	paths := artifactProxy(t, source, proxy)
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String()
	env := []string{
		"GOENV=off", "GOFLAGS=-modcacherw", "GOWORK=off", "GOPRIVATE=", "GONOPROXY=none",
		"GOPATH=" + filepath.Join(t.TempDir(), "gopath"),
		"GOPROXY=" + uri + "," + cachedProxy(t) + ",https://proxy.golang.org", "GOSUMDB=sum.golang.org",
		"GONOSUMDB=" + libraryPath + "," + libraryPath + "/*",
		"GOMODCACHE=" + filepath.Join(t.TempDir(), "modcache"),
	}
	// Act / Assert: resolve all modules and run semantic mapping, gRPC and OTLP fixtures.
	consumeMapping(t, root, env, candidateVersion, paths)
}

func TestIntegrationRunnableExamples(t *testing.T) {
	// Arrange: discover executable examples instead of maintaining a second inventory.
	root := repoRoot(t)
	packages := strings.Fields(
		command(t, root, nil, "go", "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}{{end}}`, "./examples/..."),
	)
	if len(packages) == 0 {
		t.Fatal("no executable examples discovered")
	}
	// Act / Assert: every example must complete successfully.
	for _, path := range packages {
		t.Run(path, func(t *testing.T) {
			command(t, root, nil, "go", "run", path)
		})
	}
}
