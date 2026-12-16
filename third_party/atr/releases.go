package atrcorpus

import (
	"archive/zip"
	"bytes"
	"embed"
	"io/fs"
)

//go:embed releases/*.zip
var releases embed.FS

// Release opens the immutable rules and license archive for a pinned upstream tag.
func Release(tag string) (fs.FS, error) {
	data, err := releases.ReadFile("releases/" + tag + ".zip")
	if err != nil {
		return nil, err
	}
	return zip.NewReader(bytes.NewReader(data), int64(len(data)))
}
