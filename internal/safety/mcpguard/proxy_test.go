package mcpguard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMCPGuardWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	clientIn, toProxy := io.Pipe()
	fromProxy, clientOut := io.Pipe()
	defer toProxy.Close()
	defer fromProxy.Close()

	done := make(chan error, 1)
	evidence := make(chan Check, 10)
	go func() {
		defer clientIn.Close()
		defer clientOut.Close()
		done <- Run(ctx, []string{os.Args[0], "-test.run=^TestMCPGuardServer$", "--", "child"},
			clientIn, clientOut, os.Stderr, func(_ context.Context, check Check) bool {
				evidence <- check
				return check.Tool != "denied_call" && !(check.Response && check.Tool == "denied_result")
			})
	}()
	defer func() {
		_ = toProxy.Close()
		_ = fromProxy.Close()
		if err := <-done; err != nil {
			t.Errorf("MCP wrapper exit: %v", err)
		}
	}()

	reader := bufio.NewReader(fromProxy)
	send := func(frame string) {
		t.Helper()
		if _, err := fmt.Fprint(toProxy, frame+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		got, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(got, "\n")
	}
	wantFrame := func(expected string) {
		t.Helper()
		if got := read(); got != expected {
			t.Errorf("got %s, want %s", got, expected)
		}
	}

	send(`{ "jsonrpc":"2.0", "method":"initialize", "id":"init", "params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}} }`)
	wantFrame(testMCPEchoInitialize)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	wantFrame(testMCPEchoNotification)

	// The server issues its own request with an ID that coincides with the
	// outstanding client call. It must pass through in both directions.
	send(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"echo","arguments":{"greeting":"hello","lang":"en"}},"id":10}`)
	wantFrame(testMCPEchoServerRequest)
	send(`{"jsonrpc":"2.0","id":10,"result":{"ok":true}}`)
	wantFrame(testMCPEchoResult)

	send(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"denied_call"},"id":"request-\u0064enied"}`)
	var blockedCall message
	if got := read(); json.Unmarshal([]byte(got), &blockedCall) != nil ||
		string(blockedCall["id"]) != `"request-\u0064enied"` || !strings.Contains(string(blockedCall["result"]), `"isError":true`) {
		t.Fatalf("pre-call denial lost the id or error indicator: %s", got)
	}

	send(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"denied_result"},"id":12}`)
	var blockedResult message
	if got := read(); json.Unmarshal([]byte(got), &blockedResult) != nil ||
		string(blockedResult["id"]) != "12" || !strings.Contains(string(blockedResult["result"]), `"isError":true`) ||
		strings.Contains(got, "fixture-content") {
		t.Fatalf("post-call denial leaked the result or lost the id: %s", got)
	}

	for _, want := range []Check{
		{Tool: "echo", Content: "echo greeting: hello\nlang: en"},
		{Tool: "echo", Content: "hello\n{\"ok\":true}", Response: true},
		{Tool: "denied_call", Content: "denied_call "},
		{Tool: "denied_result", Content: "denied_result "},
		{Tool: "denied_result", Content: `{"type":"resource","resource":{"text":"fixture-content"}}`, Response: true},
	} {
		select {
		case got := <-evidence:
			if got != want {
				t.Errorf("evaluated %#v, want %#v", got, want)
			}
		default:
			t.Fatalf("missing evaluation %#v", want)
		}
	}
}

const testMCPEchoInitialize = `{ "jsonrpc":"2.0","id":"init", "result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1.0"}} }`
const testMCPEchoNotification = `{ "jsonrpc":"2.0","method":"notifications/tools/list_changed" }`
const testMCPEchoServerRequest = `{ "jsonrpc":"2.0","id":10,"method":"ping" }`
const testMCPEchoResult = `{ "jsonrpc":"2.0","id":1e1,"result":{"content":[{"type":"text","text":"hello"}],"structuredContent":{"ok":true}} }`

func TestMCPGuardServer(t *testing.T) {
	if os.Args[len(os.Args)-1] != "child" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg message
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		switch msg.method() {
		case "initialize":
			fmt.Println(testMCPEchoInitialize)
		case "notifications/initialized":
			fmt.Println(testMCPEchoNotification)
		case "tools/call":
			switch string(msg["id"]) {
			case "10":
				fmt.Println(testMCPEchoServerRequest)
			case "12":
				fmt.Println(`{"jsonrpc":"2.0","id":12,"result":{"content":[{"type":"resource","resource":{"text":"fixture-content"}}]}}`)
			default:
				os.Exit(3) // Only the two allowed requests may reach the actual child.
			}
		default:
			if string(msg["id"]) != "10" || string(msg["result"]) != `{"ok":true}` {
				os.Exit(4)
			}
			fmt.Println(testMCPEchoResult)
		}
	}
	if scanner.Err() != nil {
		os.Exit(5)
	}
	os.Exit(0)
}

func TestMCPGuardFraming(t *testing.T) {
	for _, tt := range []struct{ name, frame, want string }{
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"tools/call"}]` + "\n", "expected one MCP JSON-RPC"},
		{"duplicate control key", `{"jsonrpc":"2.0","method":"tools/call","method":"ping","id":1}` + "\n", "expected one MCP JSON-RPC"},
		{"unterminated", `{"jsonrpc":"2.0","method":"ping","id":1}`, "incomplete MCP stdio frame"},
		{"ambiguous response", `{"jsonrpc":"2.0","method":"ping","id":1,"result":{}}` + "\n", "invalid MCP JSON-RPC method frame"},
		{"oversized", strings.Repeat(" ", maxFrameBytes) + "\n", "exceeds 4 MiB"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := relay(strings.NewReader(tt.frame), func(message, []byte) error {
				t.Error("invalid frame was forwarded")
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}
