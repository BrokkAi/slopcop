// Package testshard runs a test binary's tests in several processes at once.
//
// Tests that change the environment with t.Setenv, or swap package
// variables, cannot call t.Parallel. Each process has its own environment and
// its own package variables, so running disjoint sets of those tests in
// separate copies of the test binary runs them at the same time without
// sharing anything. A package opts in from its TestMain:
//
//	func TestMain(m *testing.M) {
//		if code, ran := testshard.Run(); ran {
//			os.Exit(code)
//		}
//		os.Exit(m.Run())
//	}
//
// SLOPCOP_TEST_SHARDS sets how many processes run, and 1 turns sharding off.
// A run that names tests with -run, lists them, or writes a profile or
// coverage is not sharded.
package testshard

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

const (
	// shardEnv marks a process this package started, so it runs its
	// tests itself instead of sharding again.
	shardEnv = "SLOPCOP_TEST_SHARD"
	// countEnv sets the number of processes.
	countEnv = "SLOPCOP_TEST_SHARDS"
	// maxDefault caps the default count: the tests start git and other
	// processes of their own, so more shards than this mostly contend.
	maxDefault = 4
)

// unshardedFlags are flags that choose tests or collect results in one
// place, so a run that sets any of them runs in one process.
var unshardedFlags = []string{
	"test.run", "test.skip", "test.list", "test.bench", "test.fuzz",
	"test.coverprofile", "test.gocoverdir", "test.cpuprofile", "test.memprofile",
	"test.blockprofile", "test.mutexprofile", "test.trace",
}

// Run runs the binary's tests in child processes when it should, and reports
// the exit code and true when it did. It returns false when the caller should
// run the tests itself with m.Run. It parses the command line flags.
func Run() (int, bool) {
	if !flag.Parsed() {
		flag.Parse()
	}
	if os.Getenv(shardEnv) != "" {
		return 0, false
	}
	count := shardCount()
	if count < 2 {
		return 0, false
	}
	for _, name := range unshardedFlags {
		if f := flag.Lookup(name); f != nil && f.Value.String() != f.DefValue {
			return 0, false
		}
	}
	names, err := listTests()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testshard: %v; running in one process\n", err)
		return 0, false
	}
	shards := split(names, count)
	if len(shards) < 2 {
		return 0, false
	}
	return runShards(shards), true
}

// shardCount is the number of processes to run: SLOPCOP_TEST_SHARDS when
// set, else the CPU count up to maxDefault.
func shardCount() int {
	if value := strings.TrimSpace(os.Getenv(countEnv)); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			fmt.Fprintf(os.Stderr, "testshard: %s=%q is not a positive number; running in one process\n", countEnv, value)
			return 1
		}
		return n
	}
	return min(runtime.NumCPU(), maxDefault)
}

// listTests asks a copy of this binary for its top-level tests, examples
// and fuzz targets, in source order.
func listTests() ([]string, error) {
	command := exec.Command(os.Args[0], "-test.list=.")
	command.Env = append(os.Environ(), shardEnv+"=list")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("listing tests: %v: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	var names []string
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		name := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Example") || strings.HasPrefix(name, "Fuzz") {
			names = append(names, name)
		}
	}
	return names, scanner.Err()
}

// split deals names into at most count groups in turn. Tests next to each
// other in a file tend to cost alike, so dealing them spreads the slow ones.
func split(names []string, count int) [][]string {
	count = min(count, len(names))
	shards := make([][]string, count)
	for i, name := range names {
		shards[i%count] = append(shards[i%count], name)
	}
	return shards
}

// runShards runs each group in its own copy of the binary, with the flags
// this one got, and prints each one's output whole once it ends, so the
// output of one test is never split by another's. It returns 1 when any copy
// failed.
func runShards(shards [][]string) int {
	var (
		mu     sync.Mutex
		failed bool
		wg     sync.WaitGroup
	)
	for i, names := range shards {
		wg.Add(1)
		go func() {
			defer wg.Done()
			quoted := make([]string, len(names))
			for j, name := range names {
				quoted[j] = regexp.QuoteMeta(name)
			}
			args := append(append([]string{}, os.Args[1:]...), "-test.run=^("+strings.Join(quoted, "|")+")$")
			command := exec.Command(os.Args[0], args...)
			command.Env = append(os.Environ(), shardEnv+"="+strconv.Itoa(i+1))
			var out bytes.Buffer
			command.Stdout = &out
			command.Stderr = &out
			err := command.Run()
			mu.Lock()
			defer mu.Unlock()
			_, _ = os.Stdout.Write(out.Bytes())
			if err != nil {
				failed = true
				fmt.Fprintf(os.Stdout, "testshard: shard %d of %d: %v\n", i+1, len(shards), err)
			}
		}()
	}
	wg.Wait()
	if failed {
		return 1
	}
	return 0
}
