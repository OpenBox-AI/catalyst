package devconfig

import (
	"os"
	"syscall"
)

// readOpenFlags is a plain read open: Windows has no FIFO that an open of a
// path can block on, and the descriptor is still checked to be regular.
const readOpenFlags = os.O_RDONLY

// Opening the reparse point itself lets descriptor validation reject the link.
const noFollowOpenFlags = syscall.FILE_FLAG_OPEN_REPARSE_POINT
