package main

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// runs tells whether go test, called with a part's -run and -skip, runs
// the test of this name (TestA, or TestA/sub). As in package testing, a
// pattern is cut at its slashes and each level of the name must match the
// level of the pattern, if the pattern has it; -skip leaves out a test
// only when the pattern has no more levels than the name.
func runs(t *testing.T, args []string, name string) bool {
	t.Helper()
	run, skip := "", ""
	for i := 0; i < len(args); i += 2 {
		switch args[i] {
		case "-run":
			run = args[i+1]
		case "-skip":
			skip = args[i+1]
		default:
			t.Fatalf("unexpected argument %q", args[i])
		}
	}
	levels := strings.Split(name, "/")
	matches := func(pattern string) (ok, partial bool) {
		pats := strings.Split(pattern, "/")
		for i, level := range levels {
			if i >= len(pats) {
				break
			}
			if !regexp.MustCompile(pats[i]).MatchString(level) {
				return false, false
			}
		}
		return true, len(levels) < len(pats)
	}
	if run != "" {
		if ok, _ := matches(run); !ok {
			return false
		}
	}
	if skip != "" {
		if ok, partial := matches(skip); ok && !partial {
			return false
		}
	}
	return true
}

// runsOnce fails the test unless name runs in exactly one part of pkg.
func runsOnce(t *testing.T, shards [][]shardPart, pkg string, name string) {
	t.Helper()
	n := 0
	for _, s := range shards {
		for _, p := range s {
			if p.pkg != pkg {
				continue
			}
			// A subtest runs where its test runs and it is let through
			top, _, _ := strings.Cut(name, "/")
			if runs(t, p.args(), top) && runs(t, p.args(), name) {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("%s runs %d times, want 1", name, n)
	}
}

func timesOf(seconds float64, tests map[string]float64) *pkgTime {
	return &pkgTime{Seconds: seconds, Tests: tests}
}

func TestPlanDealsLongestFirstToTheEmptiestShard(t *testing.T) {
	times := map[string]*pkgTime{
		"./a": {Seconds: 100},
		"./b": {Seconds: 90},
		"./c": {Seconds: 60},
		"./d": {Seconds: 40},
		"./e": {Seconds: 5},
	}
	shards := planShards(times, []string{"./e", "./d", "./c", "./b", "./a", "./new"}, 2, 0)
	got := make([][]string, len(shards))
	for i, parts := range shards {
		for _, p := range parts {
			if p.args() != nil {
				t.Errorf("%s was cut without --split-over", p.pkg)
			}
			got[i] = append(got[i], p.pkg)
		}
	}
	// a 100 | b 90; c to b (150); d to a (140); new to a (150); e to the
	// first of two equal shards (155). Each shard lists the longest first.
	want := [][]string{{"./a", "./d", "./new", "./e"}, {"./b", "./c"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("layout %v, want %v", got, want)
	}
	if s0, s1 := shardSeconds(shards[0]), shardSeconds(shards[1]); s0 != 155 || s1 != 150 {
		t.Errorf("shard seconds %v and %v, want 155 and 150", s0, s1)
	}
}

func TestShardRunsOnePerPartLongestFirst(t *testing.T) {
	parts := joinParts([]shardPart{
		{pkg: "./b", seconds: 50},
		{pkg: "./users", seconds: 150, split: true, test: "TestLong", names: []string{"sqlite"}},
		{pkg: "./a", seconds: 100},
		{pkg: "./big", seconds: 200, split: true, names: []string{"TestA"}},
	})
	want := [][]string{
		{"test", "-json", "-race", "-run", "^(TestA)$", "./big"},
		{"test", "-json", "-race", "-run", "^TestLong$/^(sqlite)$", "./users"},
		{"test", "-json", "-race", "./a"},
		{"test", "-json", "-race", "./b"},
	}
	if runs := shardRuns(parts, []string{"-race"}); !reflect.DeepEqual(runs, want) {
		t.Errorf("go test runs %q, want %q", runs, want)
	}
}

func TestPartsOfAPackageRunOneAfterTheOther(t *testing.T) {
	parts := joinParts([]shardPart{
		{pkg: "./a", seconds: 100},
		{pkg: "./users", seconds: 150, split: true, test: "TestLong", names: []string{"sqlite"}},
		{pkg: "./users", seconds: 50, split: true, rest: true, others: []string{"TestLong"}},
	})
	if got, want := packageQueues(parts), [][]int{{0, 2}, {1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("queues %v, want %v", got, want)
	}
}

func TestPoolRunsInOrderAndAtMostSlotsAtATime(t *testing.T) {
	var mu sync.Mutex
	running, most := 0, 0
	var started []int
	inPool(12, 3, func(i int) {
		mu.Lock()
		started = append(started, i)
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
	})
	if most != 3 {
		t.Errorf("%d ran at a time, want 3", most)
	}
	if len(started) != 12 {
		t.Fatalf("%d started, want 12", len(started))
	}
	// A call starts only after the calls three before it took their slot
	for pos, i := range started {
		if i > pos+2 {
			t.Errorf("call %d started as number %d", i, pos+1)
		}
	}
}

func TestPlanCutsALongPackageAndRunsEveryTestOnce(t *testing.T) {
	tests := map[string]float64{}
	for i := 0; i < 40; i++ {
		tests[fmt.Sprintf("Test%02d", i)] = float64(i + 1)
	}
	sum := 0.0
	for _, s := range tests {
		sum += s
	}
	times := map[string]*pkgTime{
		"./big":   timesOf(sum, tests),
		"./small": {Seconds: 30},
	}
	shards := planShards(times, []string{"./big", "./small"}, 4, 250)
	// 820 seconds over 250 is four parts, one per shard
	parts := 0
	for _, s := range shards {
		for _, p := range s {
			if p.pkg == "./big" {
				parts++
				if p.seconds > 260 {
					t.Errorf("a part of ./big takes %.0f seconds, more than the 250 it was cut for", p.seconds)
				}
			}
		}
	}
	if parts != 4 {
		t.Fatalf("./big in %d parts, want 4", parts)
	}
	// Every measured test and a test the times do not know yet run once
	for _, name := range append(sortedKeys(tests), "TestNew") {
		runsOnce(t, shards, "./big", name)
	}
}

// Tests that came after the times were measured: a package is cut by what it
// takes with them, they are dealt out like the others, and one that is gone
// takes no time.
func TestPlanDealsOutTestsNewerThanTheTimes(t *testing.T) {
	times := map[string]*pkgTime{
		"./grown": timesOf(200, map[string]float64{"TestOld1": 50, "TestOld2": 50, "TestGone": 110}),
		"./small": {Seconds: 30},
	}
	source := "package grown\n\nfunc TestMain(m *testing.M) {}\n\nfunc helper(t *testing.T) {}\n\nfunc FuzzOne(f *testing.F) {}\n"
	names := []string{"FuzzOne", "TestOld1", "TestOld2"}
	for i := range 9 {
		names = append(names, fmt.Sprintf("TestNew%d", i))
	}
	for _, n := range names[1:] {
		source += "\nfunc " + n + "(t *testing.T) {\n}\n"
	}
	file := filepath.Join(t.TempDir(), "grown_test.go")
	if err := os.WriteFile(file, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	now, err := withNewTests(times, []testPackage{{name: "./grown", files: []string{file}}, {name: "./small"}, {name: "./new"}})
	if err != nil {
		t.Fatal(err)
	}
	// Two of 50 seconds and ten of the average 70. The package took 200
	// seconds when its tests took 210
	if got, want := now["./grown"].Seconds, 800.0*200/210; math.Abs(got-want) > 0.1 {
		t.Errorf("./grown counts %.1f seconds, want %.1f", got, want)
	}
	if got := sortedKeys(now["./grown"].Tests); !slices.Equal(got, slices.Sorted(slices.Values(names))) {
		t.Errorf("tests of ./grown: %v, want %v", got, names)
	}
	shards := planShards(now, []string{"./grown", "./small", "./new"}, 4, 250)
	for i, s := range shards {
		for _, p := range s {
			if p.pkg == "./grown" && p.seconds > 250 {
				t.Errorf("shard %d has %.0f seconds of ./grown, more than the 250 it was to be cut for", i+1, p.seconds)
			}
		}
	}
	for _, n := range append(names, "TestThePatternMissed") {
		runsOnce(t, shards, "./grown", n)
	}
}

// Every shard makes the plan for itself, so two that differ leave tests out
// and run others twice. The times of this repository have many parts of
// almost the same length, where the last digit of a sum decides.
func TestEveryShardMakesTheSamePlan(t *testing.T) {
	times, err := readTestTimes(filepath.Join("..", "..", "..", filepath.FromSlash(testTimesFile)))
	if err != nil {
		t.Fatal(err)
	}
	for set, byPackage := range times.Sets {
		pkgs := slices.Sorted(maps.Keys(byPackage))
		first := planShards(byPackage, pkgs, 12, 240)
		for range 20 {
			if !reflect.DeepEqual(planShards(byPackage, pkgs, 12, 240), first) {
				t.Errorf("%s: two plans from the same times differ", set)
				break
			}
		}
	}
}

func TestPlanJoinsPartsOfAPackageInOneShard(t *testing.T) {
	tests := map[string]float64{"TestA": 50, "TestB": 40, "TestC": 30, "TestD": 20}
	times := map[string]*pkgTime{"./big": timesOf(140, tests)}
	// Three parts on two shards: two of them share one
	shards := planShards(times, []string{"./big"}, 2, 50)
	for i, s := range shards {
		if len(s) != 1 {
			t.Fatalf("shard %d runs %d parts of ./big, want 1", i+1, len(s))
		}
	}
	for _, name := range []string{"TestA", "TestB", "TestC", "TestD", "TestNew"} {
		runsOnce(t, shards, "./big", name)
	}
}

func TestPlanKeepsThePartsOfAPackageApart(t *testing.T) {
	times := map[string]*pkgTime{
		"./big": timesOf(200, map[string]float64{"TestA": 100, "TestB": 100}),
		"./x":   {Seconds: 150},
	}
	// x 150 | big 100; the second part of big goes beside x, not beside
	// the first one, where it would wait for it
	shards := planShards(times, []string{"./big", "./x"}, 2, 150)
	for i, s := range shards {
		n := 0
		for _, p := range s {
			if p.pkg == "./big" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("shard %d has %d parts of ./big, want 1", i+1, n)
		}
	}
}

func TestPlanSpreadsAPackageWhenEveryShardHasPartOfIt(t *testing.T) {
	times := map[string]*pkgTime{
		"./big": timesOf(400, map[string]float64{"TestA": 100, "TestB": 100, "TestC": 100, "TestD": 100}),
		"./x":   {Seconds: 250},
	}
	// x 250 | big 100, then big 100 beside x. Every shard has a part of
	// big now: the last two go where big has the least time, not where the
	// load is least, or one shard would run 300 seconds of big in a row
	shards := planShards(times, []string{"./big", "./x"}, 2, 100)
	for i, s := range shards {
		big := 0.0
		for _, p := range s {
			if p.pkg == "./big" {
				big += p.seconds
			}
		}
		if big > 200 {
			t.Errorf("shard %d runs %.0f seconds of ./big in a row, want at most 200", i+1, big)
		}
	}
	for _, name := range []string{"TestA", "TestB", "TestC", "TestD", "TestNew"} {
		runsOnce(t, shards, "./big", name)
	}
}

func TestPlanCutsALongTestBySubtests(t *testing.T) {
	pt := timesOf(480, map[string]float64{"TestLong": 400, "TestX": 50, "TestY": 30})
	pt.Subtests = map[string]map[string]float64{
		"TestLong": {"sqlite": 100, "sqlite-go": 100, "postgres": 100, "postgres-go": 100},
		"TestX":    {"one": 25, "two": 25},
	}
	shards := planShards(map[string]*pkgTime{"./users": pt}, []string{"./users"}, 3, 250)
	// TestLong in two parts of 200 seconds, the other tests in one of 80
	var seconds []float64
	for _, s := range shards {
		for _, p := range s {
			seconds = append(seconds, p.seconds)
		}
	}
	if !reflect.DeepEqual(seconds, []float64{200, 200, 80}) {
		t.Errorf("parts of %v seconds, want 200, 200 and 80", seconds)
	}
	for _, name := range []string{"TestX", "TestY", "TestNew", "TestX/one",
		"TestLong/sqlite", "TestLong/sqlite-go", "TestLong/postgres", "TestLong/postgres-go", "TestLong/new"} {
		runsOnce(t, shards, "./users", name)
	}
	if got := shards[0][0].args(); !reflect.DeepEqual(got, []string{"-run", `^TestLong$/^(postgres|sqlite)$`}) {
		t.Errorf("shard 1 runs %q", got)
	}
}

func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// test2json lines of a run with a passing and a failing package.
const testJSON = `{"Action":"start","Package":"example.com/m/ok"}
{"Action":"run","Package":"example.com/m/ok","Test":"TestFine"}
{"Action":"output","Package":"example.com/m/ok","Test":"TestFine","Output":"=== RUN   TestFine\n"}
{"Action":"output","Package":"example.com/m/ok","Test":"TestFine","Output":"    fine_test.go:9: quiet\n"}
{"Action":"output","Package":"example.com/m/ok","Test":"TestFine","Output":"--- PASS: TestFine (2.50s)\n"}
{"Action":"pass","Package":"example.com/m/ok","Test":"TestFine","Elapsed":2.5}
{"Action":"output","Package":"example.com/m/ok","Output":"PASS\n"}
{"Action":"output","Package":"example.com/m/ok","Output":"ok  \texample.com/m/ok\t2.6s\n"}
{"Action":"pass","Package":"example.com/m/ok","Elapsed":2.6}
{"Action":"run","Package":"example.com/m/bad","Test":"TestBroken"}
{"Action":"output","Package":"example.com/m/bad","Test":"TestBroken","Output":"=== RUN   TestBroken\n"}
{"Action":"run","Package":"example.com/m/bad","Test":"TestBroken/sub"}
{"Action":"output","Package":"example.com/m/bad","Test":"TestBroken/sub","Output":"    bad_test.go:12: got 1, want 2\n"}
{"Action":"output","Package":"example.com/m/bad","Test":"TestBroken/sub","Output":"--- FAIL: TestBroken/sub (0.10s)\n"}
{"Action":"fail","Package":"example.com/m/bad","Test":"TestBroken/sub","Elapsed":0.1}
{"Action":"output","Package":"example.com/m/bad","Test":"TestBroken","Output":"--- FAIL: TestBroken (0.20s)\n"}
{"Action":"fail","Package":"example.com/m/bad","Test":"TestBroken","Elapsed":0.2}
{"Action":"run","Package":"example.com/m/bad","Test":"TestHangs"}
{"Action":"output","Package":"example.com/m/bad","Test":"TestHangs","Output":"=== RUN   TestHangs\n"}
{"Action":"output","Package":"example.com/m/bad","Output":"panic: test timed out after 1s\n"}
{"Action":"output","Package":"example.com/m/bad","Output":"FAIL\texample.com/m/bad\t1.0s\n"}
{"Action":"fail","Package":"example.com/m/bad","Elapsed":1.0}
`

func TestOutputShowsFailuresAndKeepsTimes(t *testing.T) {
	var buf bytes.Buffer
	o := newTestOutput(&buf, "example.com/m")
	o.read(strings.NewReader(testJSON))
	code := o.summary()
	if code != 1 {
		t.Errorf("exit status %d, want 1", code)
	}
	want := "ok  \texample.com/m/ok\t2.6s\n" +
		"    bad_test.go:12: got 1, want 2\n" +
		"--- FAIL: TestBroken/sub (0.10s)\n" +
		"=== RUN   TestBroken\n" +
		"--- FAIL: TestBroken (0.20s)\n" +
		"panic: test timed out after 1s\n" +
		"FAIL\texample.com/m/bad\t1.0s\n" +
		"=== RUN   TestHangs\n" +
		"\n1 packages passed, 1 failed\n" +
		"FAIL ./bad\n" +
		"--- FAIL ./bad TestBroken/sub\n"
	if got := buf.String(); got != want {
		t.Errorf("output:\n%s\nwant:\n%s", got, want)
	}
	if got := o.times["./ok"]; got == nil || got.Seconds != 2.6 || got.Tests["TestFine"] != 2.5 {
		t.Errorf("times of ./ok: %+v", got)
	}
	want2 := &pkgTime{Seconds: 1, Tests: map[string]float64{"TestBroken": 0.2}, Subtests: map[string]map[string]float64{"TestBroken": {"sub": 0.1}}}
	if got := o.times["./bad"]; !reflect.DeepEqual(got, want2) {
		t.Errorf("times of ./bad: %+v, want %+v", got, want2)
	}
}

func TestOutputPassesWithoutFailures(t *testing.T) {
	var buf bytes.Buffer
	o := newTestOutput(&buf, "example.com/m")
	o.read(strings.NewReader(strings.SplitAfter(testJSON, `"Elapsed":2.6}`+"\n")[0]))
	if code := o.summary(); code != 0 {
		t.Errorf("exit status %d, want 0:\n%s", code, buf.String())
	}
}

func TestMergeAddsPartsAndReplacesSets(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, tt *testTimes) string {
		path := filepath.Join(dir, name)
		if err := writeTestTimes(path, tt); err != nil {
			t.Fatal(err)
		}
		return path
	}
	out := write("times.json", &testTimes{About: "kept", Sets: map[string]map[string]*pkgTime{
		"go-race-sqlite":   {"./gone": {Seconds: 5}},
		"go-race-postgres": {"./console": {Seconds: 600}},
	}})
	big := func(seconds float64, tests map[string]float64, subs map[string]map[string]float64) *pkgTime {
		return &pkgTime{Seconds: seconds, Tests: tests, Subtests: subs}
	}
	a := write("a.json", &testTimes{Sets: map[string]map[string]*pkgTime{
		"go-race-sqlite": {
			"./big":  big(100, map[string]float64{"TestA": 90}, map[string]map[string]float64{"TestA": {"x": 50, "y": 40}}),
			"./tiny": timesOf(3, map[string]float64{"TestT": 3}),
		},
	}})
	b := write("b.json", &testTimes{Sets: map[string]map[string]*pkgTime{
		"go-race-sqlite": {
			"./big": big(50, map[string]float64{"TestA": 10, "TestB": 40}, map[string]map[string]float64{"TestA": {"x": 10}, "TestB": {"z": 40}}),
		},
	}})
	r := runCommand(testShards, dir, "merge", "--out", out, a, b)
	if r.code != 0 {
		t.Fatalf("merge: %d %s", r.code, r.stderr)
	}
	got, err := readTestTimes(out)
	if err != nil {
		t.Fatal(err)
	}
	// TestB is under a minute: its subtests are left out
	want := &testTimes{About: "kept", Sets: map[string]map[string]*pkgTime{
		"go-race-sqlite": {
			"./big":  big(150, map[string]float64{"TestA": 100, "TestB": 40}, map[string]map[string]float64{"TestA": {"x": 60, "y": 40}}),
			"./tiny": {Seconds: 3},
		},
		"go-race-postgres": {"./console": {Seconds: 600}},
	}}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := os.ReadFile(out)
		t.Errorf("merged:\n%s", gotJSON)
	}
}

func TestShardFlagsRefuseRunAndSkip(t *testing.T) {
	r := runCommand(testShards, t.TempDir(), "run", "--set", "x", "--shards", "2", "--shard", "1", "--", "-race", "-run", "TestA")
	if r.code != 2 || !strings.Contains(r.stderr, "set -run, -skip and -json themselves") {
		t.Errorf("got %d %q", r.code, r.stderr)
	}
	r = runCommand(testShards, t.TempDir(), "run", "--set", "x", "--shards", "2", "--shard", "3")
	if r.code != 2 || !strings.Contains(r.stderr, "--shard must be between 1 and 2") {
		t.Errorf("got %d %q", r.code, r.stderr)
	}
}

// --postgres keeps the packages whose tests run on PostgreSQL too: a test
// file that uses storetest.Each or storetest.Postgres, or reads
// NEODESK_TEST_POSTGRES_DSN, in the package or its external test package.
func TestPostgresPackagesAreTheOnesWhoseTestsUsePostgres(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":                 "module example.com/m\n\ngo 1.22\n",
		"each/each_test.go":      "package each\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { storetest.Each(t, nil) }\n",
		"env/env_test.go":        "package env_test\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestB(t *testing.T) { _ = os.Getenv(\"NEODESK_TEST_POSTGRES_DSN\") }\n",
		"only/only_test.go":      "package only\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) { _ = storetest.SQLite(t) }\n",
		"plain/plain.go":         "package plain\n",
		"plain/plain_test.go":    "package plain\n\nimport \"testing\"\n\nfunc TestD(t *testing.T) {}\n",
		"postgres/pg_test.go":    "package postgres\n\nimport \"testing\"\n\nfunc TestE(t *testing.T) { _ = storetest.Postgres(t) }\n",
		"postgres/other_test.go": "package postgres\n",
		"origin/origin_test.go":  "package origin\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { storetest.EachMigrated(t, nil) }\n",
	}
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all, err := packagesWithTests(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := postgresPackages(all)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"./each", "./env", "./origin", "./postgres"}; !slices.Equal(got, want) {
		t.Errorf("postgresPackages = %v, want %v", got, want)
	}
}

// The packages of this module whose tests open PostgreSQL through
// NEODESK_TEST_POSTGRES_DSN, by the variable's name, storetest.PostgresEnv
// or storetest's helpers, are all in the --postgres set: a new way of
// spelling it that the pattern misses fails here.
func TestPostgresPackagesHoldTheOnesThatOpenPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("lists the module's packages with go list")
	}
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	all, err := packagesWithTests(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := postgresPackages(all)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		".", "./billing", "./cli", "./cluster", "./clustertest", "./console/authn",
		"./console/backup", "./console/store", "./db", "./migrate",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("the --postgres set lacks %s, whose tests open PostgreSQL", want)
		}
	}
}

// A run is complete when every test of the source has a result from one of
// its shards, and the shards had the same plan: a test cut by its subtests
// has a result when only some of them ran.
func TestCheckFindsWhatNoShardRan(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(testTimesFile, `{"sets":{}}`)
	write("m/go.mod", "module example.com/m\n\ngo 1.22\n")
	write("m/a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {}\n")
	write("m/b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n")
	write("m/b/race_test.go", "//go:build race\n\npackage b\n\nimport \"testing\"\n\nfunc TestUnderRace(t *testing.T) {}\n")
	shard := func(k int, plan, pkgs string) {
		t.Helper()
		write(fmt.Sprintf("times/test-times-s-%d/test-times.json", k), `{"plan":"`+plan+`","sets":{"s":{`+pkgs+`}}}`)
	}
	check := func(flags ...string) (int, string) {
		var out bytes.Buffer
		code := testShards(root, append([]string{"check", "--set", "s", "--shards", "2", "--dir", "m", "--results", filepath.Join(root, "times")}, flags...), &out, &out)
		return code, out.String()
	}
	const a, b, c = `"./a":{"tests":{"TestA":1}}`, `"./a":{"tests":{"TestB":0}}`, `"./b":{"tests":{"TestC":1}}`
	shard(1, "x", a+","+c)
	shard(2, "x", b)
	if code, out := check(); code != 0 || !strings.Contains(out, "all 3 tests have a result") {
		t.Errorf("a complete run: exit %d, %s", code, out)
	}
	if code, out := check("--", "-race"); code != 1 || !strings.Contains(out, "./b: TestUnderRace") {
		t.Errorf("a test that is only there with -race has no result: exit %d, %s", code, out)
	}
	shard(2, "x", c)
	if code, out := check(); code != 1 || !strings.Contains(out, "./a: TestB\n") || !strings.Contains(out, "1 of the 3 tests") {
		t.Errorf("a test without a result: exit %d, %s", code, out)
	}
	shard(1, "x", a+`,"./a2":{}`)
	shard(2, "x", b)
	if code, out := check(); code != 1 || !strings.Contains(out, "./b: none of its 1 tests") {
		t.Errorf("a package without a result: exit %d, %s", code, out)
	}
	shard(1, "x", a+","+c)
	shard(2, "y", b)
	if code, out := check(); code != 1 || !strings.Contains(out, "2 different plans") {
		t.Errorf("shards with different plans: exit %d, %s", code, out)
	}
	if err := os.RemoveAll(filepath.Join(root, "times", "test-times-s-2")); err != nil {
		t.Fatal(err)
	}
	shard(1, "x", a+","+b+","+c)
	if code, out := check(); code != 1 || !strings.Contains(out, "no results of shard 2 of 2") {
		t.Errorf("a shard that wrote nothing: exit %d, %s", code, out)
	}
}

// A part that hangs is named with the test it is in (#961).
func TestOutputNamesWhatStillRuns(t *testing.T) {
	var buf bytes.Buffer
	o := newTestOutput(&buf, "example.com/m")
	begin := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	o.running[0] = runningPart{part: shardPart{pkg: "./hangs"}, begin: begin}
	o.running[1] = runningPart{part: shardPart{pkg: "./building"}, begin: begin.Add(time.Minute)}
	o.running[2] = runningPart{part: shardPart{pkg: "./young"}, begin: begin.Add(4 * time.Minute)}
	o.read(strings.NewReader(`{"Time":"2026-12-07T08:01:00Z","Action":"run","Package":"example.com/m/hangs","Test":"TestDone"}
{"Time":"2026-12-07T08:01:01Z","Action":"pass","Package":"example.com/m/hangs","Test":"TestDone","Elapsed":1}
{"Time":"2026-12-07T08:01:30Z","Action":"run","Package":"example.com/m/hangs","Test":"TestWaits"}
{"Time":"2026-12-07T08:02:00Z","Action":"run","Package":"example.com/m/hangs","Test":"TestWaits/forever"}
`))
	o.report(begin.Add(5*time.Minute), 2*time.Minute)
	want := "still running after 5m0s: ./hangs, in TestWaits/forever 3m0s\n" +
		"still running after 4m0s: ./building\n"
	if got := buf.String(); got != want {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}
}

// A part never gets more than what is left of the shard's time, and a late
// one still gets a minute.
func TestTimeoutFlagIsWhatIsLeft(t *testing.T) {
	for elapsed, want := range map[time.Duration]string{
		0: "-timeout=24m0s", 10 * time.Minute: "-timeout=14m0s", 25 * time.Minute: "-timeout=1m0s",
	} {
		if got := timeoutFlag(24*time.Minute, elapsed); got != want {
			t.Errorf("after %v: %s, want %s", elapsed, got, want)
		}
	}
}
