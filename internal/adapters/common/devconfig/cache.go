package devconfig

import (
	"os"
	"reflect"
	"sync"
	"time"
)

type fileCache[T any] struct {
	mu    sync.Mutex
	stamp fileStamp
	val   T
	ok    bool
}

type fileStamp struct {
	path    string
	size    int64
	modTime time.Time
	missing bool
}

func stampOf(path string) fileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{path: path, missing: true}
	}
	return fileStamp{path: path, size: fi.Size(), modTime: fi.ModTime()}
}

func (c *fileCache[T]) get(path string, load func() T) T {
	s := stampOf(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && c.stamp == s {
		return c.val
	}
	c.val = load()
	c.stamp = s
	c.ok = true
	return c.val
}

var (
	managedCache fileCache[managedState]
	userCache    fileCache[userState]
	readCount    struct {
		mu sync.Mutex
		n  int
	}
)

type userState struct {
	cfg  DevConfig
	keys map[string]bool
	err  error
}

func countRead() {
	readCount.mu.Lock()
	readCount.n++
	readCount.mu.Unlock()
}

// ReadCount reports how many times a config file has actually been loaded.
func ReadCount() int {
	readCount.mu.Lock()
	defer readCount.mu.Unlock()
	return readCount.n
}

func cachedManaged() managedState {
	pinned.mu.Lock()
	if pinned.depth > 0 && pinned.managed != nil {
		defer pinned.mu.Unlock()
		return *pinned.managed
	}
	pinned.mu.Unlock()

	st := managedCache.get(ManagedConfigPath(), func() managedState {
		countRead()
		return loadManagedUncached()
	})

	pinned.mu.Lock()
	if pinned.depth > 0 && pinned.managed == nil {
		pinned.managed = &st
	}
	pinned.mu.Unlock()
	return st
}

func cachedUser() userState {
	pinned.mu.Lock()
	if pinned.depth > 0 && pinned.user != nil {
		defer pinned.mu.Unlock()
		return *pinned.user
	}
	pinned.mu.Unlock()

	path := DefaultConfigPath()
	st := userCache.get(path, func() userState {
		countRead()
		cfg, err := Load(path)
		return userState{cfg: cfg, keys: configKeysUncached(path), err: err}
	})

	pinned.mu.Lock()
	if pinned.depth > 0 && pinned.user == nil {
		pinned.user = &st
	}
	pinned.mu.Unlock()
	return st
}

// HookConfigValidator captures the same configuration the hook's resolvers
// used. Read outside the invocation cache before dispatch so a policy change
// during a model call or human confirmation requires a fresh evaluation.
func HookConfigValidator() func() bool {
	managed, user := cachedManaged(), cachedUser()
	path := DefaultConfigPath()
	return func() bool {
		cfg, err := Load(path)
		return (err == nil) == (user.err == nil) && reflect.DeepEqual(user.cfg, cfg) &&
			reflect.DeepEqual(managed, loadManagedUncached())
	}
}

// userAtCaches holds one cache per named dev.json, for resolveBoolAt. A lane
// daemon asks about a tool's own file on every event it sends. Keyed on the
// file's stamp (size and modification time), never on a time-to-live, so a
// change is seen on the next ask, and an unchanged file is not read again.
var userAtCaches sync.Map // path -> *fileCache[userState]

func cachedUserAt(path string) userState {
	c, _ := userAtCaches.LoadOrStore(path, &fileCache[userState]{})
	return c.(*fileCache[userState]).get(path, func() userState {
		countRead()
		cfg, err := Load(path)
		return userState{cfg: cfg, keys: configKeysUncached(path), err: err}
	})
}

var pinned struct {
	mu      sync.Mutex
	depth   int
	managed *managedState
	user    *userState
}

// Pin freezes config reads until the returned function is called, so
// everything decided inside one gate sees one version of the file.
func Pin() (release func()) {
	pinned.mu.Lock()
	pinned.depth++
	pinned.mu.Unlock()
	return func() {
		pinned.mu.Lock()
		defer pinned.mu.Unlock()
		if pinned.depth--; pinned.depth <= 0 {
			pinned.depth = 0
			pinned.managed, pinned.user = nil, nil
		}
	}
}
