package review

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestReviewersStartTogether checks that reviewers on different adapters
// start at the same time: each fake answers initialize, and opens its
// session, only once the other has got that far, so starting them one at a
// time would time out. The fakes wait for each other with no cap of their
// own, since a Windows runner can take over a second to launch the second
// one; the review's timeout is what a start made one at a time runs into.
func TestReviewersStartTogether(t *testing.T) {
	root, capture, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Flash}, Timeout: 30 * time.Second, Adapters: map[string][]string{"codex": fakeAdapter("start-overlap", "gpt-6.10-terra", trace), "dsh": fakeAdapter("start-overlap", "deepseek-flash", trace)}}}
	v := Run(context.Background(), store, capture, opts)
	if v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	// Commands that are not npx install nothing, so their starts overlap
	// from the launch on.
	events := traceEvents(t, trace)
	if i := slices.Index(events, "initialized"); i < 0 || strings.Count(strings.Join(events[:i], "\n"), "initialize") != 2 {
		t.Fatalf("the adapters did not initialize together: %q", events)
	}
}

// TestInstallsOfOnePackageTakeTurns checks that two reviewers of one npx
// package take turns from launch to their initialize reply, when npx installs
// the package, and then open their sessions together.
func TestInstallsOfOnePackageTakeTurns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the npx stand-in is a shell script")
	}
	root, capture, store := reviewRepo(t)
	trace := filepath.Join(t.TempDir(), "trace")
	bin := t.TempDir()
	npx := filepath.Join(bin, "npx")
	script := "#!/bin/sh\nexec env SLOPCOP_FAKE_ACP=1 " + shellQuote(os.Args[0]) + " -test.run=^TestFakeAgent$ -- \"$@\"\n"
	if err := os.WriteFile(npx, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	command := []string{npx, "--yes", "@example/fake-acp@1.0.0", "--fake-mode=start-together", "--fake-model=gpt-6.10-terra,gpt-6.1-sol", "--fake-trace=" + trace}
	opts := Options{Root: root, Intent: "request", Settings: Settings{Reviewers: []Family{Terra, Sol}, Timeout: 5 * time.Second, Adapters: map[string][]string{"codex": command}}}
	v := Run(context.Background(), store, capture, opts)
	if v.Status != StatusClean {
		t.Fatalf("%+v", v)
	}
	var starts []string
	for _, e := range traceEvents(t, trace) {
		if e == "initialize" || e == "initialized" {
			starts = append(starts, e)
		}
	}
	if strings.Join(starts, ",") != "initialize,initialized,initialize,initialized" {
		t.Fatalf("two starts of one npx package overlapped: %q", starts)
	}
}

func TestNpxPackage(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"npx", "--yes", "@agentclientprotocol/codex-acp@2.18.0"}, "@agentclientprotocol/codex-acp@2.18.0"},
		{[]string{"/usr/local/bin/npx", "--yes", "opencode-ai@1.18.26", "acp", "--flag"}, "opencode-ai@1.18.26"},
		{[]string{"NPX.CMD", "pkg@2"}, "pkg@2"},
		{[]string{"npx", "--yes", "-p", "@google/gemini-cli@1", "-c", "cd /tmp && exec gemini"}, "@google/gemini-cli@1"},
		{[]string{"npx", "--yes"}, unknownPackage},
		{[]string{"npx", "--registry", "https://registry.example", "pkg@1"}, unknownPackage},
		{[]string{"npx", "--yes", "-p", "b@1", "-p", "a@1", "-c", "run"}, unknownPackage},
		{[]string{"npx", "-p", "a@1", "-c", "acp", "-p", "b@1"}, unknownPackage},
		{[]string{"npx", "--package=pkg@2", "bin"}, unknownPackage},
		{[]string{"npm", "exec", "--yes", "--", "pkg@3"}, unknownPackage},
		{[]string{"npm", "--silent", "x", "pkg@3"}, unknownPackage},
		{[]string{"npm", "install", "pkg"}, ""},
		{[]string{"/opt/bin/codex-acp"}, ""},
		{nil, ""},
	} {
		if got := npxPackage(tc.argv); got != tc.want {
			t.Errorf("npxPackage(%q) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}

// TestEnterInstallWaitsForTheSamePackage checks that a second start of one
// package waits for the first to be let go, that another package does not
// wait, and that a canceled wait ends.
func TestEnterInstallWaitsForTheSamePackage(t *testing.T) {
	ctx := context.Background()
	argv := []string{"npx", "--yes", "@example/gate-test@1"}
	release, err := enterInstall(ctx, argv)
	if err != nil {
		t.Fatal(err)
	}
	other, err := enterInstall(ctx, []string{"npx", "--yes", "@example/gate-other@1"})
	if err != nil {
		t.Fatal(err)
	}
	other()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = enterInstall(canceled, argv); err == nil {
		t.Fatal("a canceled wait entered a held gate")
	}
	entered := make(chan func())
	go func() {
		next, err := enterInstall(ctx, argv)
		if err != nil {
			t.Error(err)
		}
		entered <- next
	}()
	select {
	case <-entered:
		t.Fatal("a second start of one package did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	release()
	select {
	case next := <-entered:
		next()
	case <-time.After(5 * time.Second):
		t.Fatal("the second start never entered")
	}
}

// TestUnknownPackageWaitsForEveryStart checks that a command whose package
// cannot be told never starts alongside another npx start, which may be of the
// same package, in either order.
func TestUnknownPackageWaitsForEveryStart(t *testing.T) {
	ctx := context.Background()
	known := []string{"npx", "--yes", "@example/known@1"}
	unknown := []string{"npx", "--registry", "https://registry.example", "@example/known@1"}
	waits := func(first, second []string) {
		t.Helper()
		release, err := enterInstall(ctx, first)
		if err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if _, err = enterInstall(short, second); err == nil {
			t.Fatalf("%q started while %q held its gate", second, first)
		}
		release()
		next, err := enterInstall(ctx, second)
		if err != nil {
			t.Fatal(err)
		}
		next()
	}
	waits(known, unknown)
	waits(unknown, known)
	waits(unknown, unknown)
}

func traceEvents(t *testing.T, trace string) []string {
	t.Helper()
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}
