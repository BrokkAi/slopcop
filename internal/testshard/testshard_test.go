package testshard

import (
	"reflect"
	"testing"
)

func TestSplitDealsNamesInTurn(t *testing.T) {
	got := split([]string{"A", "B", "C", "D", "E"}, 2)
	want := [][]string{{"A", "C", "E"}, {"B", "D"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split = %v, want %v", got, want)
	}
}

func TestSplitMakesNoEmptyShard(t *testing.T) {
	got := split([]string{"A", "B"}, 4)
	want := [][]string{{"A"}, {"B"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split = %v, want %v", got, want)
	}
}

func TestShardCountReadsTheEnvironment(t *testing.T) {
	for value, want := range map[string]int{"3": 3, "1": 1, "0": 1, "many": 1} {
		t.Setenv(countEnv, value)
		if got := shardCount(); got != want {
			t.Errorf("%s=%q: shardCount = %d, want %d", countEnv, value, got, want)
		}
	}
	t.Setenv(countEnv, "")
	if got := shardCount(); got < 1 || got > maxDefault {
		t.Errorf("default shardCount = %d, want 1 to %d", got, maxDefault)
	}
}
