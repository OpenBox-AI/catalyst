package hookflow

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFileT(path, body string) error { return os.WriteFile(path, []byte(body), 0o644) }

func evalPath(t *testing.T, p string) string {
	t.Helper()
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}
