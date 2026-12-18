//go:build !integration && !e2e

package scripts_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type releaseFixture struct{ repo, remote, source, initialRefs string }

func newReleaseFixture(t *testing.T) releaseFixture {
	t.Helper()
	base := t.TempDir()
	// Synthetic repositories must never inherit transport, credentials or signing overrides.
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(base, "gitconfig")
	write(t, config, nil)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "3")
	for i, key := range []string{"commit.gpgSign", "tag.gpgSign", "push.gpgSign"} {
		t.Setenv("GIT_CONFIG_KEY_"+strconv.Itoa(i), key)
		t.Setenv("GIT_CONFIG_VALUE_"+strconv.Itoa(i), "false")
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	repo := filepath.Join(base, "caller")
	remote := filepath.Join(base, "remote.git")
	command(t, base, nil, "git", "init", "--bare", "--quiet", remote)
	command(t, base, nil, "git", "init", "--quiet", "-b", "main", repo)
	for _, pair := range [][2]string{{"user.name", "Fixture"}, {"user.email", "fixture@example.invalid"}, {"commit.gpgsign", "false"}, {"tag.gpgsign", "false"}} {
		command(t, repo, nil, "git", "config", pair[0], pair[1])
	}
	command(t, repo, nil, "git", "remote", "add", "origin", remote)
	write(t, filepath.Join(repo, "scripts/release.sh"), read(t, filepath.Join(repoRoot(t), "scripts/release.sh")))
	write(t, filepath.Join(repo, "scripts/candidate.py"), read(t, filepath.Join(repoRoot(t), "scripts/candidate.py")))
	write(t, filepath.Join(repo, "docs/releases/v0.9.0/NOTICE.md"), []byte("# metry v0.9.0\n"))
	write(t, filepath.Join(repo, "docs/releases/v0.11.0/NOTICE.md"), []byte("# metry v0.11.0\n"))
	write(t, filepath.Join(repo, "go.mod"), []byte("module example.invalid/fixture\n\ngo 1.27.1\n"))
	write(t, filepath.Join(repo, "fixture.go"), []byte("package fixture\n"))
	write(
		t,
		filepath.Join(repo, "packages/test/go.mod"),
		[]byte(
			"module example.invalid/fixture/packages/test\n\ngo 1.27.1\n\nrequire example.invalid/fixture v0.0.0\n\nreplace example.invalid/fixture => ../..\n",
		),
	)
	write(
		t,
		filepath.Join(repo, "packages/test/adapter.go"),
		[]byte("package adapter\nimport _ \"example.invalid/fixture\"\n"),
	)
	write(
		t,
		filepath.Join(repo, "Makefile"),
		[]byte(`lint test test-integration test-e2e test-live vuln cover fuzz bench:
	@test ! -f reject-check
modules:
	@printf '.\npackages/test\n'
`),
	)
	command(t, repo, nil, "git", "add", ".")
	command(t, repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "fixture")
	command(t, repo, nil, "git", "push", "origin", "main")
	initialRefs := command(t, repo, nil, "git", "ls-remote", "--refs", remote)
	write(t, filepath.Join(repo, "source.txt"), []byte("unpublished source\n"))
	command(t, repo, nil, "git", "add", "source.txt")
	command(t, repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "source")
	source := command(t, repo, nil, "git", "rev-parse", "HEAD")
	return releaseFixture{repo: repo, remote: remote, source: source, initialRefs: initialRefs}
}

func (f releaseFixture) invoke(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return f.invokeAnswer(t, "y\n", args...)
}

func (f releaseFixture) invokeAnswer(t *testing.T, answer string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	shell := os.Getenv("METRY_TEST_BASH")
	if shell == "" {
		shell = "bash"
	}
	cmd := exec.CommandContext(ctx, shell, append([]string{"scripts/release.sh"}, args...)...)
	isolateProcess(cmd)
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(), "GOWORK=off", "GONOSUMDB=example.invalid/*")
	cmd.Stdin = strings.NewReader(answer)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestReleasePreservesCallerAndPublishesExactRefs(t *testing.T) {
	// Arrange: unrelated local tag and private untracked contents.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "tag", "unrelated")
	write(t, filepath.Join(f.repo, "private.txt"), []byte("private"))
	before := command(t, f.repo, nil, "git", "status", "--porcelain")
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert.
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "rev-parse", "HEAD"); got != f.source {
		t.Fatal("caller HEAD changed")
	}
	if got := command(t, f.repo, nil, "git", "status", "--porcelain"); got != before {
		t.Fatal("caller contents changed")
	}
	refs := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	if !strings.Contains(refs, "refs/tags/v0.0.1") || strings.Contains(refs, "unrelated") {
		t.Fatalf("wrong refs %s", refs)
	}
	for _, op := range []string{"inspect", "resume", "finish"} {
		if out, err := f.invoke(t, op); err != nil {
			t.Fatalf("%s: %v\n%s", op, err, out)
		}
	}
}

func TestReleaseRejectsDirtySourceAndFailedGate(t *testing.T) {
	for _, mode := range []string{"dirty", "staged", "gate"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			f := newReleaseFixture(t)
			arrangeFailure(t, &f, mode)
			// Act.
			out, err := f.invoke(t, "patch", f.source)
			// Assert.
			if err == nil {
				t.Fatalf("unexpected success: %s", out)
			}
			if mode == "gate" {
				if out, err := f.invoke(t, "resume"); err == nil {
					t.Fatal(out)
				}
			}
			if refs := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); refs != f.initialRefs {
				t.Fatalf("gate published %s", refs)
			}
		})
	}
}

func TestReleaseRecoveryAfterRejectedPush(t *testing.T) {
	// Arrange: actual remote rejecting hook.
	f := newReleaseFixture(t)
	hook := filepath.Join(f.remote, "hooks/pre-receive")
	write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	// Act: failure keeps immutable candidate; subsequent retry publishes that same object.
	out, err := f.invoke(t, "patch", f.source)
	if err == nil {
		t.Fatalf("rejected push succeeded: %s", out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	candidate := string(read(t, filepath.Join(record, "candidate")))
	if err = os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if out, err = f.invoke(t, "resume"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Assert.
	if string(read(t, filepath.Join(record, "candidate"))) != candidate {
		t.Fatal("retry replaced candidate")
	}
	if !strings.Contains(
		command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote),
		strings.TrimSpace(candidate),
	) {
		t.Fatal("wrong published object")
	}
}

func TestReleaseRejectsChangedCandidateAndUnknownOutcome(t *testing.T) {
	for _, mode := range []string{"candidate", "unknown", "destination", "collision"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange: retain a candidate after rejecting publication.
			f := newReleaseFixture(t)
			hook := filepath.Join(f.remote, "hooks/pre-receive")
			write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
			if err := os.Chmod(hook, 0700); err != nil {
				t.Fatal(err)
			}
			if out, err := f.invoke(t, "patch", f.source); err == nil {
				t.Fatalf("expected rejection: %s", out)
			}
			record := filepath.Join(f.repo, ".git/library-releases/active")
			switch mode {
			case "candidate":
				write(t, filepath.Join(record, "checkout/fixture.go"), []byte("package changed\n"))
			case "unknown":
				write(t, filepath.Join(record, "status"), []byte("unknown\n"))
			case "destination":
				command(t, f.repo, nil, "git", "remote", "set-url", "origin", f.remote+"-other")
			case "collision":
				write(t, filepath.Join(record, "refs"), []byte("refs/tags/v0.0.1 "+strings.Repeat("0", 40)+"\n"))
			}
			if err := os.Remove(hook); err != nil {
				t.Fatal(err)
			}
			// Act / Assert.
			assertBlockedResume(t, f, mode)
		})
	}
}

func TestReleaseChecksSelectedSource(t *testing.T) {
	// Arrange: current HEAD differs from the explicitly selected, failing source.
	f := newReleaseFixture(t)
	write(t, filepath.Join(f.repo, "reject-check"), []byte("failure"))
	command(t, f.repo, nil, "git", "add", "reject-check")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "failing source")
	selected := command(t, f.repo, nil, "git", "rev-parse", "HEAD")
	command(t, f.repo, nil, "git", "rm", "reject-check")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "passing head")
	// Act.
	out, err := f.invoke(t, "patch", selected)
	// Assert: checking only the current passing HEAD would incorrectly publish.
	if err == nil {
		t.Fatalf("unverified source published: %s", out)
	}
	if refs := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); refs != f.initialRefs {
		t.Fatal(refs)
	}
}

func TestReleaseRequiresAtomicPush(t *testing.T) {
	// Arrange: server does not advertise the required atomic capability.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "--git-dir="+f.remote, "config", "receive.advertiseAtomic", "false")
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert: no silent fallback to non-atomic publication.
	if err == nil {
		t.Fatalf("non-atomic release succeeded: %s", out)
	}
	if refs := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); refs != f.initialRefs {
		t.Fatal(refs)
	}
}

func TestReleaseUnknownRequiresSuccessfulInspection(t *testing.T) {
	// Arrange: prepared candidate after server rejection.
	f := newReleaseFixture(t)
	hook := filepath.Join(f.remote, "hooks/pre-receive")
	write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := f.invoke(t, "patch", f.source); err == nil {
		t.Fatal(out)
	}
	moved := f.remote + "-offline"
	if err := os.Rename(f.remote, moved); err != nil {
		t.Fatal(err)
	}
	// Act: unavailable remote observation records unknown.
	if out, err := f.invoke(t, "inspect"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	if strings.TrimSpace(string(read(t, filepath.Join(record, "status")))) != "unknown" {
		t.Fatal("unknown not retained")
	}
	if err := os.Rename(moved, f.remote); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	// Assert: resume remains blocked until inspect resolves uncertainty.
	if out, err := f.invoke(t, "resume"); err == nil {
		t.Fatalf("unknown resume succeeded: %s", out)
	}
	if out, err := f.invoke(t, "inspect"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := f.invoke(t, "resume"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestReleaseRetainsInterruptedCandidate(t *testing.T) {
	// Arrange: emulate interruption after candidate/ref creation, before phase bookkeeping.
	f := newReleaseFixture(t)
	hook := filepath.Join(f.remote, "hooks/pre-receive")
	write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := f.invoke(t, "patch", f.source); err == nil {
		t.Fatal(out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	candidate := string(read(t, filepath.Join(record, "candidate")))
	write(t, filepath.Join(record, "phase"), []byte("preparing\n"))
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if string(read(t, filepath.Join(record, "candidate"))) != candidate {
		t.Fatal("candidate replaced after interruption")
	}
}

func TestReleaseRejectsExistingTags(t *testing.T) {
	for _, location := range []string{"local", "remote"} {
		t.Run(location, func(t *testing.T) {
			// Arrange: an annotated tag already reserves the next adapter version.
			f := newReleaseFixture(t)
			tag := "packages/test/v0.0.1"
			command(t, f.repo, nil, "git", "tag", "-a", tag, "-m", "reserved")
			if location == "remote" {
				command(t, f.repo, nil, "git", "push", "origin", "refs/tags/"+tag)
				command(t, f.repo, nil, "git", "tag", "-d", tag)
			}
			before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			// Act.
			out, err := f.invoke(t, "patch", f.source)
			// Assert: no overwritten tag and no partial root publication.
			if err == nil || !strings.Contains(out, "tag collision") {
				t.Fatalf("collision accepted: %v %s", err, out)
			}
			if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != before {
				t.Fatal("remote changed after collision")
			}
		})
	}
}

func TestReleaseObservesSuccessfulPushDespiteTransportError(t *testing.T) {
	// Arrange: transport reports failure after the real atomic push has completed.
	f := newReleaseFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := filepath.Join(bin, "git")
	write(t, shim, []byte(`#!/bin/bash
case " $* " in
*' push --atomic --no-signed '*) "$REAL_GIT" "$@"; exit 75 ;;
*' push '*) exit 76 ;;
*) exec "$REAL_GIT" "$@" ;;
esac
`))
	if err = os.Chmod(shim, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert: exact remote identities resolve ambiguity, without a second candidate.
	if err != nil || !strings.Contains(out, "Published and verified") {
		t.Fatalf("publication was not observed: %v %s", err, out)
	}
}

func TestReleaseBreakVersionPolicy(t *testing.T) {
	for _, baseline := range []string{"v0.8.1", "v1.2.3"} {
		t.Run(baseline, func(t *testing.T) {
			// Arrange: version selection must use the destination's root tags.
			f := newReleaseFixture(t)
			command(t, f.repo, nil, "git", "tag", baseline)
			command(t, f.repo, nil, "git", "push", "origin", "refs/tags/"+baseline)
			before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			// Act.
			out, err := f.invoke(t, "break", f.source)
			// Assert.
			refs := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			if baseline == "v1.2.3" {
				if err == nil || !strings.Contains(out, "import-version migration") || refs != before {
					t.Fatalf("unprepared major migration: %v %s", err, out)
				}
			} else if err != nil || !strings.Contains(refs, "refs/tags/packages/test/v0.9.0") {
				t.Fatalf("incorrect v0 break: %v %s", err, out)
			}
		})
	}
}

func TestReleasePublishesSourceAndPreparedManifests(t *testing.T) {
	// Arrange: release an older ancestor while the caller remains ahead.
	f := newReleaseFixture(t)
	write(t, filepath.Join(f.repo, "later.txt"), []byte("later\n"))
	command(t, f.repo, nil, "git", "add", "later.txt")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "later")
	head := command(t, f.repo, nil, "git", "rev-parse", "HEAD")
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert.
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "rev-parse", "main"); got != f.source {
		t.Fatalf("main = %s, want source %s", got, f.source)
	}
	if got := command(t, f.repo, nil, "git", "rev-parse", "HEAD"); got != head {
		t.Fatal("local main moved")
	}
	changed := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "diff", "--name-only", "main", "v0.0.1")
	if changed != "packages/test/go.mod\npackages/test/go.sum" {
		t.Fatalf("expected proxy checksums for nested module: %s", changed)
	}
	sourceMod := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "show", "main:packages/test/go.mod")
	candidateMod := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "show", "v0.0.1:packages/test/go.mod")
	if !strings.Contains(sourceMod, "replace") || strings.Contains(candidateMod, "replace") ||
		!strings.Contains(candidateMod, "v0.0.1") {
		t.Fatalf("source/candidate manifests: %s / %s", sourceMod, candidateMod)
	}
}

func TestReleaseRejectsInvalidMain(t *testing.T) {
	for _, mode := range []string{"detached", "feature", "foreign-source", "diverged", "missing-remote-main", "legacy-record", "previous-format"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			f := newReleaseFixture(t)
			switch mode {
			case "detached":
				command(t, f.repo, nil, "git", "checkout", "--detach")
			case "feature":
				command(t, f.repo, nil, "git", "checkout", "-b", "feature")
			case "foreign-source":
				command(t, f.repo, nil, "git", "checkout", "-b", "feature")
				command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--allow-empty", "-m", "foreign")
				f.source = command(t, f.repo, nil, "git", "rev-parse", "HEAD")
				command(t, f.repo, nil, "git", "checkout", "main")
			case "diverged":
				command(t, f.repo, nil, "git", "checkout", "-b", "remote-change", "HEAD^")
				command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--allow-empty", "-m", "remote")
				command(t, f.repo, nil, "git", "push", "origin", "HEAD:main")
				command(t, f.repo, nil, "git", "checkout", "main")
			case "missing-remote-main":
				command(t, f.repo, nil, "git", "--git-dir="+f.remote, "update-ref", "-d", "refs/heads/main")
			case "previous-format":
				write(t, filepath.Join(f.repo, ".git/library-releases/active/format"), []byte("2\n"))
			case "legacy-record":
				if err := os.MkdirAll(filepath.Join(f.repo, ".git/metry-releases/shell-active"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
			// Act.
			out, err := f.invoke(t, "patch", f.source)
			// Assert.
			if err == nil {
				t.Fatalf("unsafe release: %s", out)
			}
			if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != before {
				t.Fatal("remote changed")
			}
		})
	}
}

func TestReleaseRecoveryAfterMainAdvances(t *testing.T) {
	// Arrange: complete a publication, then move remote main forward.
	f := newReleaseFixture(t)
	if out, err := f.invoke(t, "patch", f.source); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	candidate := string(read(t, filepath.Join(record, "candidate")))
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--allow-empty", "-m", "next work")
	command(t, f.repo, nil, "git", "push", "origin", "main")
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert: ancestry proves source delivery; recovery must never rewind main.
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != before {
		t.Fatal("recovery changed refs")
	}
	if got := string(read(t, filepath.Join(record, "candidate"))); got != candidate {
		t.Fatal("candidate changed")
	}
}

func TestReleaseRejectsMainAdvancingDuringPreparation(t *testing.T) {
	// Arrange: a prepared candidate was retained after rejected push.
	f := newReleaseFixture(t)
	hook := filepath.Join(f.remote, "hooks/pre-receive")
	write(t, hook, []byte("#!/bin/sh\nexit 1\n"))
	if err := os.Chmod(hook, 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := f.invoke(t, "patch", f.source); err == nil {
		t.Fatal(out)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--allow-empty", "-m", "newer main")
	command(t, f.repo, nil, "git", "push", "origin", "main")
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert: unpublished tags cannot cause the branch to rewind to the older source.
	if err == nil || !strings.Contains(out, "fast-forward") {
		t.Fatalf("%v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != before {
		t.Fatal("remote changed")
	}
}

func TestReleaseRecoversMissingRemoteMainBeforePreparation(t *testing.T) {
	// Arrange: initial remote prerequisite fails before any candidate is prepared.
	f := newReleaseFixture(t)
	baseline := strings.Fields(f.initialRefs)[0]
	command(t, f.repo, nil, "git", "--git-dir="+f.remote, "update-ref", "-d", "refs/heads/main")
	if out, err := f.invoke(t, "patch", f.source); err == nil {
		t.Fatal(out)
	}
	command(t, f.repo, nil, "git", "--git-dir="+f.remote, "update-ref", "refs/heads/main", baseline)
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert: a fresh transaction starts after the prerequisite is restored.
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "rev-parse", "main"); got != f.source {
		t.Fatal("source was not published")
	}
}

func TestReleaseDeclinedPublicationRetainsCandidate(t *testing.T) {
	// Arrange: source gates pass, but the exact publication is declined.
	f := newReleaseFixture(t)
	// Act.
	out, err := f.invokeAnswer(t, "n\n", "patch", f.source)
	// Assert: no refs moved and the prepared candidate survives for inspection/retry.
	if err == nil || !strings.Contains(out, "candidate retained") {
		t.Fatalf("declined publication: %v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != f.initialRefs {
		t.Fatal("decline published refs")
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	candidate := string(read(t, filepath.Join(record, "candidate")))
	version := string(read(t, filepath.Join(record, "version")))
	if out, err := f.invoke(t, "finish"); err == nil {
		t.Fatalf("unpublished candidate archived: %s", out)
	}
	for _, operation := range []string{"inspect", "resume"} {
		if out, err := f.invoke(t, operation); err != nil {
			t.Fatalf("%s: %v %s", operation, err, out)
		}
	}
	if string(read(t, filepath.Join(record, "candidate"))) != candidate ||
		string(read(t, filepath.Join(record, "version"))) != version {
		t.Fatal("recovery replaced candidate/version")
	}
}

func TestReleaseRejectsMismatchedModuleDirectory(t *testing.T) {
	// Arrange: nested import path disagrees with its discovered directory.
	f := newReleaseFixture(t)
	write(
		t,
		filepath.Join(f.repo, "packages/test/go.mod"),
		[]byte("module example.invalid/fixture/wrong\n\ngo 1.27.1\n"),
	)
	command(t, f.repo, nil, "git", "add", "packages/test/go.mod")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "wrong module")
	f.source = command(t, f.repo, nil, "git", "rev-parse", "HEAD")
	// Act.
	out, err := f.invoke(t, "patch", f.source)
	// Assert.
	if err == nil || !strings.Contains(out, "unexpected module path") {
		t.Fatalf("mismatched module accepted: %v %s", err, out)
	}
	if got := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote); got != f.initialRefs {
		t.Fatal("invalid module published")
	}
}

func TestUnsignedBreak(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "push", "origin", "HEAD:refs/tags/v0.10.2",
		"HEAD:refs/tags/team/refs/tags/v0.42.3", "HEAD:refs/tags/v0.0100.1")
	for _, key := range []string{"commit.gpgsign", "push.gpgsign", "tag.gpgsign"} {
		command(t, f.repo, nil, "git", "config", key, "true")
	}
	command(t, f.repo, nil, "git", "config", "gpg.program", "/nonexistent")
	// Act.
	if out, err := f.invokeAnswer(t, "n\n", "break", f.source); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	out, err := f.invoke(t, "resume")
	// Assert.
	if err != nil {
		t.Fatal(out)
	}
	for _, ref := range []string{"v0.11.0", "packages/test/v0.11.0"} {
		obj := command(t, f.repo, nil, "git", "--git-dir="+f.remote, "cat-file", "-p", ref)
		if !strings.HasPrefix(obj, "tree ") || strings.Contains(obj, "gpgsig") {
			t.Fatal(obj)
		}
	}
}

func TestReleasePreflight(t *testing.T) {
	for _, mode := range []string{"notice", "insteadOf", "pushInsteadOf"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange.
			f := newReleaseFixture(t)
			if mode != "notice" {
				command(t, f.repo, nil, "git", "config", "url.ssh://example.invalid/."+mode, f.remote)
			}
			// Act.
			out, err := f.invoke(t, "break", f.source)
			// Assert.
			if err == nil || (mode == "notice" && !strings.Contains(out, "NOTICE")) ||
				(mode != "notice" && !strings.Contains(out, "rewrit")) {
				t.Fatal(out)
			}
			if _, err = os.Stat(filepath.Join(f.repo, ".git/library-releases/active")); !os.IsNotExist(err) {
				t.Fatal("active after preflight failure")
			}
			if mode != "notice" {
				command(t, f.repo, nil, "git", "config", "--unset", "url.ssh://example.invalid/."+mode)
			}
			if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
				t.Fatal("remote changed")
			}
		})
	}
}

func TestReleaseAbandonBeforePush(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	write(
		t,
		filepath.Join(f.repo, "packages/test/go.mod"),
		[]byte("module example.invalid/fixture/packages/test\n\ngo 1.27.1\nreplace example.invalid/other => ../..\n"),
	)
	command(t, f.repo, nil, "git", "add", ".")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "bad graph")
	// Act.
	for _, op := range []string{"patch", "resume"} {
		if out, err := f.invoke(t, op); err == nil || !strings.Contains(out, "replacement") {
			t.Fatal(out)
		}
	}
	if out, err := f.invoke(t, "abandon"); err != nil {
		t.Fatal(out)
	}
	// Assert.
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("remote changed")
	}
	command(t, f.repo, nil, "git", "revert", "--no-gpg-sign", "--no-edit", "HEAD")
	if out, err := f.invoke(t, "patch"); err != nil {
		t.Fatal(out)
	}
}

func TestReleaseRechecksVersionAndProof(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	proof := filepath.Join(f.repo, ".git/library-releases/active/passed")
	original := read(t, proof)
	write(t, proof, []byte("mismatch"))
	// Act and assert.
	if out, err := f.invoke(t, "resume"); err == nil || !strings.Contains(out, "proof changed") {
		t.Fatal(out)
	}
	write(t, proof, original)
	command(t, f.repo, nil, "git", "push", "origin", "HEAD:refs/tags/v0.1.0")
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	if out, err := f.invoke(t, "resume"); err == nil || !strings.Contains(out, "version changed") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal("version drift published")
	}
}

func arrangeFailure(t *testing.T, f *releaseFixture, mode string) {
	t.Helper()
	if mode == "gate" {
		write(t, filepath.Join(f.repo, "reject-check"), []byte("fail"))
		command(t, f.repo, nil, "git", "add", "reject-check")
		command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "--quiet", "-m", "reject gate")
		f.source = command(t, f.repo, nil, "git", "rev-parse", "HEAD")
	} else {
		write(t, filepath.Join(f.repo, "fixture.go"), []byte("package changed\n"))
		if mode == "staged" {
			command(t, f.repo, nil, "git", "add", "fixture.go")
		}
	}
}

func TestReleaseExactNotice(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	write(t, filepath.Join(f.repo, "docs/releases/v0.1.0/NOTICE.md"), []byte("# metry v0.1.01\n\nv0.1.0\n"))
	command(t, f.repo, nil, "git", "add", ".")
	command(t, f.repo, nil, "git", "commit", "--no-gpg-sign", "-m", "wrong notice")
	// Act.
	out, err := f.invokeAnswer(t, "n\n", "break")
	// Assert.
	if err == nil || !strings.Contains(out, "wrong NOTICE") {
		t.Fatal(out)
	}
}

func TestReleaseMainOnlyAfterAttempt(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	write(t, filepath.Join(f.repo, ".git/library-releases/active/attempted"), []byte("yes\n"))
	command(t, f.repo, nil, "git", "push", "origin", "main")
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err == nil || !strings.Contains(out, "partial") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal("partial publication changed")
	}
}

func assertBlockedResume(t *testing.T, f releaseFixture, mode string) {
	t.Helper()
	want := map[string]string{
		"candidate":   "candidate is dirty",
		"unknown":     "run inspect",
		"destination": "origin destination changed",
		"collision":   "ref inventory record changed",
	}
	if out, err := f.invoke(t, "resume"); err == nil || !strings.Contains(out, want[mode]) {
		t.Fatalf("unsafe resume: %s", out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("resume changed remote")
	}
}

func TestReleaseInspectIncompleteInventory(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	command(t, f.repo, nil, "git", "push", "origin", "main")
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	write(t, filepath.Join(record, "phase"), []byte("preparing\n"))
	write(t, filepath.Join(record, "refs"), nil)
	// Act.
	out, err := f.invoke(t, "inspect")
	// Assert.
	if err != nil || strings.Contains(out, "status: complete") || !strings.Contains(out, "Preparation incomplete") {
		t.Fatal(out)
	}
}

func TestReleaseRequiresCompleteLines(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	// Act / Assert.
	for name, action := range map[string]string{"refs": "resume", "modules": "abandon", "status": "resume", "phase": "resume"} {
		path := filepath.Join(record, name)
		data := read(t, path)
		write(t, path, data[:len(data)-1])
		if out, err := f.invoke(t, action); err == nil || !strings.Contains(out, "truncated record") {
			t.Fatal(out)
		}
		write(t, path, data)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("incomplete inventory published")
	}
}

func TestReleaseDeliveredGateRecovery(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invoke(t, "patch"); err != nil {
		t.Fatal(out)
	}
	proof := filepath.Join(f.repo, ".git/library-releases/active/passed")
	original := string(read(t, proof))
	before := command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote)
	// Act.
	write(t, proof, []byte("mismatch\n"))
	if out, err := f.invoke(t, "resume"); err == nil || !strings.Contains(out, "proof changed") {
		t.Fatal(out)
	}
	if err := os.Remove(proof); err != nil {
		t.Fatal(err)
	}
	if out, err := f.invoke(t, "resume"); err != nil {
		t.Fatal(out)
	}
	// Assert.
	if string(read(t, proof)) != original || command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != before {
		t.Fatal("recovery changed publication")
	}
}

func TestReleaseFailsClosedOnGitReadError(t *testing.T) {
	for _, subcommand := range []string{"status", "show-ref"} {
		t.Run(subcommand, func(t *testing.T) {
			// Arrange.
			f := newReleaseFixture(t)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			shim := filepath.Join(bin, "git")
			write(
				t,
				shim,
				[]byte(
					"#!/bin/sh\ncase \" $* \" in *' "+subcommand+" '*) exit 128 ;; esac\nexec \"$REAL_GIT\" \"$@\"\n",
				),
			)
			if err = os.Chmod(shim, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REAL_GIT", realGit)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			// Act.
			out, err := f.invoke(t, "patch")
			// Assert.
			if err == nil || !strings.Contains(out, "cannot") {
				t.Fatal(out)
			}
			if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
				t.Fatal("read failure changed remote")
			}
		})
	}
}

func TestReleaseIndeterminateAncestry(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	record := filepath.Join(f.repo, ".git/library-releases/active")
	write(t, filepath.Join(record, "attempted"), []byte("yes\n"))
	command(t, f.repo, nil, "git", "push", "origin", "main")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := filepath.Join(bin, "git")
	write(t, shim, []byte(`#!/bin/sh
case " $* " in
*" merge-base --is-ancestor $REF $REF "*) if mkdir "$ONCE"; then exit 128; fi ;;
esac
exec "$REAL_GIT" "$@"
`))
	if err = os.Chmod(shim, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REF", f.source)
	t.Setenv("ONCE", filepath.Join(bin, "failed"))
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err == nil || string(read(t, filepath.Join(record, "status"))) != "unknown\n" {
		t.Fatal(out)
	}
}

func TestReleaseRejectsAliasedTransport(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	for _, key := range []string{"url", "pushurl"} {
		command(t, f.repo, nil, "git", "config", "remote."+f.remote+"."+key, f.remote)
	}
	// Act.
	out, err := f.invoke(t, "patch")
	// Assert.
	if err == nil || !strings.Contains(out, "URL aliases") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("alias changed remote")
	}
}

func TestReleaseRejectsHiddenFile(t *testing.T) {
	// Arrange.
	f := newReleaseFixture(t)
	if out, err := f.invokeAnswer(t, "n\n", "patch"); err == nil || !strings.Contains(out, "aborted") {
		t.Fatal(out)
	}
	dir := filepath.Join(f.repo, ".git/library-releases/active/checkout")
	command(t, dir, nil, "git", "config", "status.showUntrackedFiles", "no")
	write(t, filepath.Join(dir, "extra.go"), []byte("package fixture\n"))
	// Act.
	out, err := f.invoke(t, "resume")
	// Assert.
	if err == nil || !strings.Contains(out, "candidate is dirty") {
		t.Fatal(out)
	}
	if command(t, f.repo, nil, "git", "ls-remote", "--refs", f.remote) != f.initialRefs {
		t.Fatal("dirty candidate published")
	}
}
