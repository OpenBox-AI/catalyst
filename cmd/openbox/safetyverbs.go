package main

import (
	"fmt"
	"slices"
	"sync"
)

// exitUsage is the exit code of a command that only printed its usage.
const exitUsage = 2

// routedVerbs are the safety check's verbs. dispatch routes each of them to
// whatever a file registered for it, and to the usage block until then, so a
// verb ships by adding a file that calls RegisterVerb from its init(), never by
// editing dispatch.
var routedVerbs = []string{"safety", "safetycheck", "atr", "scanner", "scan", "today", "review"}

type verbHandler func(*app, []string) int

// registry holds the verbs and init hooks other files register. Registration
// happens in init(); the mutex keeps a test's own registration safe.
var registry = struct {
	mu        sync.Mutex
	verbs     map[string]verbHandler
	initHooks []func(*app)
}{verbs: map[string]verbHandler{}}

// RegisterVerb registers the handler of one routed verb; run receives the
// arguments after the verb and returns the exit code. It panics on a verb
// dispatch does not route, a nil handler or a second registration, so a wiring
// mistake fails at start-up rather than depending on file order.
func RegisterVerb(name string, run func(args []string) int) {
	var handler verbHandler
	if run != nil {
		handler = func(_ *app, args []string) int { return run(args) }
	}
	registerAppVerb(name, handler)
}

// registerAppVerb lets a verb use the caller's configured output streams.
func registerAppVerb(name string, run verbHandler) {
	if !slices.Contains(routedVerbs, name) {
		panic(fmt.Sprintf("openbox: verb %q is not routed by dispatch", name))
	}
	if run == nil {
		panic(fmt.Sprintf("openbox: verb %q registered with a nil handler", name))
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, dup := registry.verbs[name]; dup {
		panic(fmt.Sprintf("openbox: verb %q registered twice", name))
	}
	registry.verbs[name] = run
}

func lookupVerb(name string) (verbHandler, bool) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	run, ok := registry.verbs[name]
	return run, ok
}

// runRegisteredVerb runs a routed verb, or prints usage and exits 2 when no
// file has registered it yet.
func (a *app) runRegisteredVerb(args []string) int {
	if run, ok := lookupVerb(args[0]); ok {
		return run(a, args[1:])
	}
	a.usage()
	return exitUsage
}

// RegisterInitHook adds a step `openbox init` runs after it reports the lanes.
// Hooks run once per init, in registration order.
func RegisterInitHook(fn func(*app)) {
	if fn == nil {
		panic("openbox: nil init hook")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.initHooks = append(registry.initHooks, fn)
}

func runInitHooks(a *app) {
	registry.mu.Lock()
	hooks := slices.Clone(registry.initHooks)
	registry.mu.Unlock()
	for _, fn := range hooks {
		fn(a)
	}
}
