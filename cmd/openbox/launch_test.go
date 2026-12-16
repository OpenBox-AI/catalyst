package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
)

func TestTimelineLaunchReceiver(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:18744", "[::1]:18744", "127.2.3.4:1"} {
		endpoint, args, err := parseLaunchOptions([]string{"--telemetry-addr", addr, "--", "exec", "hello"})
		if err != nil || endpoint != "http://"+addr+"/v1/logs" || strings.Join(args, " ") != "exec hello" {
			t.Fatalf("receiver %q: %q %q %v", addr, endpoint, args, err)
		}
		got := codexLaunchArgs(args, "fixture", endpoint)
		if !strings.Contains(strings.Join(got, " "), endpoint) {
			t.Fatal("launcher did not use the selected receiver")
		}
	}
	for _, addr := range []string{"localhost:8789", "0.0.0.0:8789", "192.0.2.1:8789", "[::]:8789", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:http", "http://127.0.0.1:8789", "user@127.0.0.1:8789", "127.0.0.1:8789/path", "127.0.0.1:8789?query", "127.0.0.1:8789#fragment"} {
		if _, _, err := parseLaunchOptions([]string{"--telemetry-addr", addr, "--"}); err == nil {
			t.Errorf("accepted non-loopback receiver %q", addr)
		}
	}
	for _, args := range [][]string{{"--telemetry-addr"}, {"--telemetry-addr", "127.0.0.1:18744", "exec"}, {"--telemetry-addr", "127.0.0.1:18744", "--telemetry-addr", "127.0.0.1:18745", "--"}} {
		if _, _, err := parseLaunchOptions(args); err == nil {
			t.Errorf("accepted malformed launcher options %q", args)
		}
	}
	endpoint, args, err := parseLaunchOptions([]string{"--", "exec", "hello"})
	if err != nil || endpoint != "http://127.0.0.1:8789/v1/logs" || len(args) != 2 {
		t.Fatalf("default receiver: %q %q %v", endpoint, args, err)
	}
}

func TestTimelineLaunchExporterPosition(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		insert int
	}{
		{nil, 0},
		{[]string{"exec", "--json", "hello"}, 1},
		{[]string{"-m", "resume", "exec", "hello"}, 3},
		{[]string{"exec", "--model", "fork", "resume", "ID"}, 4},
		{[]string{"exec", "--", "resume"}, 1},
		{[]string{"resume", "SESSION", "exec"}, 1},
		{[]string{"--", "exec"}, 0},
		{[]string{"e", "resume", "--last"}, 2},
		{[]string{"exec", "fork", "ID"}, 2},
	} {
		got := codexLaunchArgs(tc.args, "fixture", "http://127.0.0.1:8789/v1/logs")
		index := -1
		for i, arg := range got {
			if strings.HasPrefix(arg, "otel.exporter=") {
				index = i - 2
			}
		}
		if index != tc.insert {
			t.Errorf("%q: insertion %d, want %d", tc.args, index, tc.insert)
		}
		without := append([]string{}, got[1:tc.insert+1]...)
		without = append(without, got[tc.insert+3:]...)
		if strings.Join(without, "\x00") != strings.Join(tc.args, "\x00") {
			t.Fatal("child arguments changed")
		}
	}
}

func TestTimelineLaunchArguments(t *testing.T) {
	for _, args := range [][]string{{"exec", "--cd", "/tmp"}, {"-C/tmp"}, {"-c", "otel.exporter=none"}, {"--config=otel.exporter=none"}, {"--profile", "remote"}, {"app-server"}, {"--daemon"}, {"--dangerously-bypass-hook-trust"}, {"--disable", "hooks"}, {"--worktree"}, {"agents"}, {"queue"}, {"remote-control"}, {"exec-server"}, {"-c", `"\u006ftel".exporter="none"`}, {"-c", `features={hooks=false}`}, {"--unknown-option"}} {
		if err := validateCodexLaunchArgs(args); err == nil {
			t.Errorf("accepted conflicting arguments %q", args)
		}
	}
	for _, args := range [][]string{nil, {"exec", "--json", "inspect this"}, {"resume", "native-session"}, {"exec", "-c", "model=\"test\"", "hello"}, {"--", "prompt with -C and otel.exporter"}} {
		if err := validateCodexLaunchArgs(args); err != nil {
			t.Errorf("rejected ordinary arguments %q: %v", args, err)
		}
	}
	args := codexLaunchArgs([]string{"exec", "--json", "hello"}, "local-capability", "http://127.0.0.1:8789/v1/logs")
	if args[0] != "--no-daemon" || !strings.Contains(strings.Join(args, " "), "127.0.0.1:8789/v1/logs") {
		t.Fatal("missing supervised/local exporter config")
	}
	if args[len(args)-2] != "--json" || args[len(args)-1] != "hello" {
		t.Fatal("child arguments changed")
	}
}

func TestLaunchKeepsTheDevelopersPath(t *testing.T) {
	env := launchEnv([]string{"PATH=/developer/tools:/usr/bin", launchcontext.Env + "=stale", "HOME=/Users/dev"}, "fresh")
	want := []string{"PATH=/developer/tools:/usr/bin", "HOME=/Users/dev", launchcontext.Env + "=fresh"}
	if !slices.Equal(env, want) {
		t.Fatalf("launch environment = %v, want %v", env, want)
	}
}
