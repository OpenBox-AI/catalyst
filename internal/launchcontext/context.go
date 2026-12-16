package launchcontext

import (
	"context"
	"maps"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

type contextKey struct{}

func DefaultStore() (Store, error) {
	dir, err := devconfig.IdentityDirFor("codex")
	if err != nil {
		return Store{}, err
	}
	return Store{Dir: filepath.Join(dir, "launch-contexts")}, nil
}

// WithContext carries an immutable copy of resolved local provenance, never the
// bearer. It is deliberately separate from event metadata and remote payloads.
func WithContext(ctx context.Context, c Context) context.Context {
	c.Bindings = maps.Clone(c.Bindings)
	c.Conflicts = maps.Clone(c.Conflicts)
	return context.WithValue(ctx, contextKey{}, c)
}

func FromContext(ctx context.Context) (Context, bool) {
	c, ok := ctx.Value(contextKey{}).(Context)
	c.Bindings = maps.Clone(c.Bindings)
	c.Conflicts = maps.Clone(c.Conflicts)
	return c, ok
}

// CopyContext preserves only launch provenance when async work replaces the
// export request's cancellation with the daemon's lifetime.
func CopyContext(dst, src context.Context) context.Context {
	if c, ok := FromContext(src); ok {
		return WithContext(dst, c)
	}
	return dst
}

func ResolveContext(ctx context.Context, token string) context.Context {
	store, err := DefaultStore()
	if err != nil {
		return ctx
	}
	c, err := store.Resolve(token)
	if err != nil {
		return ctx
	}
	return WithContext(ctx, c)
}
