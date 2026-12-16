package storage

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

func statIdentAt(dirfd int, path string) (ident, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, path, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return ident{}, err
	}
	id := fromStat(&st)
	if st.Btim.Sec != 0 || st.Btim.Nsec != 0 {
		id.Birth = time.Unix(st.Btim.Sec, st.Btim.Nsec)
		id.Generation = fmt.Sprintf("%d:%d:%d", st.Gen, st.Btim.Sec, st.Btim.Nsec)
	}
	return id, nil
}
