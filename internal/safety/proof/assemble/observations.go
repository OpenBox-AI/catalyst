package assemble

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io/fs"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects/fsres"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
)

// A transcript binds ordered answers, never file names, inode numbers,
// timestamps, contents or argument values. The findings retain the conclusions
// that depend on these answers. An offline scan has no ambient file system.
type observations struct {
	resolver fsres.Resolver
	hash     hash.Hash
}

func newObservations(call Call) *observations {
	o := &observations{hash: sha256.New()}
	if !call.Offline {
		o.resolver = fsres.NewMemo(fsres.NewOS(call.CWD))
	}
	return o
}

func (o *observations) Resolve(path string, flavor effects.Flavor) fsres.Resolution {
	// Offline fixtures have an empty filesystem. Unanswered is reserved
	// for a failed live observation, which must retain uncertain reach.
	r := fsres.Resolution{Link: effects.LinkNone, Exists: fsres.No, IsDir: fsres.No, IsSymlink: fsres.No}
	if o.resolver != nil {
		r = o.resolver.Resolve(path, flavor)
	}
	o.hash.Write([]byte{1, byte(r.Exists), byte(r.IsDir), byte(r.IsSymlink), bit(r.Unanswered)})
	o.hash.Write([]byte(r.Link))
	return r
}

func (o *observations) Lstat(path string) (os.FileInfo, error) {
	if o.resolver == nil {
		return nil, fs.ErrPermission
	}
	info, err := fsres.LstatFrom(o.resolver, path)
	o.hash.Write([]byte{2, bit(err == nil), bit(info != nil && info.IsDir()), bit(info != nil && info.Mode()&os.ModeSymlink != 0)})
	return info, err
}

func (o *observations) ExpandShortPath(path string) (string, bool) {
	p, ok := fsres.ExpandShortPath(o.resolver, path)
	o.hash.Write([]byte{3, bit(ok)})
	return p, ok
}

func bit(b bool) byte {
	if b {
		return 1
	}
	return 0
}
func (o *observations) digest() string { return hex.EncodeToString(o.hash.Sum(nil)) }

// fixture reports a file in a test fixture folder that is also stored in
// one. A link that leaves the folder, or cannot be followed, is not a sample.
func (o *observations) fixture(path string, flavor effects.Flavor) bool {
	if !rules.FixturePath(path) {
		return false
	}
	r := o.Resolve(path, flavor)
	return !r.Unanswered && r.Link != effects.LinkUnresolved && (r.Physical == "" || rules.FixturePath(r.Physical))
}
