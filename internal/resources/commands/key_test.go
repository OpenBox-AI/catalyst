//go:build darwin || linux

package commands

import (
	"slices"
	"testing"
)

func TestKeysTellARetryFromAnotherCommand(t *testing.T) {
	want := Keys("bash shard.sh")
	if len(want) != 1 {
		t.Fatalf("keys %v", want)
	}
	for _, same := range []string{"bash ./shard.sh", "  bash   shard.sh ", "timeout 60 bash shard.sh", "FOO=1 nohup bash shard.sh > out.log 2>&1 &",
		"cd sub && bash shard.sh", "bash shard.sh | tail -5", "bash shard.sh; echo done"} {
		if got := Keys(same); !slices.Equal(got, want) {
			t.Errorf("%q is not the same command: %v, want %v", same, got, want)
		}
	}
	for _, other := range []string{"cat shard.sh", "bash shard.sh --one", "bash other.sh", "git add shard.sh", "echo bash shard.sh", ""} {
		if got := Keys(other); slices.Equal(got, want) {
			t.Errorf("%q is taken for the same command", other)
		}
	}
	for _, a := range []string{"while true; do sleep 1 & done", "find . -name '*.sh' -exec bash {} ;"} {
		if got := Keys(a); len(got) == 0 || !slices.Equal(got, Keys("  "+a+" ")) || slices.Equal(got, Keys(a+" # x")) {
			t.Errorf("%q is not named by its text: %v", a, got)
		}
	}
	if got := Files("timeout 9 bash ./a/shard.sh -n 4 conf.yaml"); !slices.Equal(got, []string{"./a/shard.sh", "conf.yaml"}) {
		t.Errorf("files %v", got)
	}
}
