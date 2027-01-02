package sealvfs

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// The driver is SQLite translated to Go, and it calls a VFS the way C would:
// through tables of function pointers, with files and buffers passed as
// addresses. The tables below are filled once and never move.

// sealedFile is what SQLite allocates for a file opened through this VFS:
// this header, then the file of the VFS underneath.
type sealedFile struct {
	methods uintptr // SQLite's sqlite3_file: must be first
	vfs     uintptr // index into registered
	kind    uintptr
	page    uintptr // of a log: its page size, once known
}

const fileHeader = unsafe.Sizeof(sealedFile{})

type registration struct {
	name  string
	keys  *keySet
	real  uintptr // the VFS underneath
	table uintptr // this VFS, in memory SQLite's allocator owns
}

var (
	mu         sync.Mutex
	byKey      = map[string]*registration{}
	registered []*registration
	view       atomic.Pointer[[]*registration] // what a file call reads: swapped whole
	methods    sqlite3.Tsqlite3_io_methods
	methodsSet sync.Once
)

// fp is the address the driver calls a Go function at.
func fp(f any) uintptr { return (*[2]uintptr)(unsafe.Pointer(&f))[1] }

// ptr is the memory at an address the driver passed. Those addresses are in
// SQLite's own allocations, which the Go collector neither moves nor frees.
func ptr(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

func vfsAt(addr uintptr) *sqlite3.Tsqlite3_vfs { return (*sqlite3.Tsqlite3_vfs)(ptr(addr)) }

func fileAt(addr uintptr) *sealedFile { return (*sealedFile)(ptr(addr)) }

// fn is the Go function at an address the driver holds.
func fn[F any](p uintptr) F { return *(*F)(unsafe.Pointer(&p)) }

// Name registers, once for each key, a VFS that encrypts with key, and
// returns the name to pass as the vfs parameter of a database URI.
func Name(key []byte) (string, error) {
	keys, err := deriveKeys(key)
	if err != nil {
		return "", err
	}
	mu.Lock()
	defer mu.Unlock()
	if r := byKey[keys.id]; r != nil {
		return r.name, nil
	}
	methodsSet.Do(setMethods)
	tls := libc.NewTLS()
	defer tls.Close()
	if rc := sqlite3.Xsqlite3_initialize(tls); rc != sqlite3.SQLITE_OK {
		return "", fmt.Errorf("sealvfs: sqlite did not start: %d", rc)
	}
	real := sqlite3.Xsqlite3_vfs_find(tls, 0)
	if real == 0 {
		return "", fmt.Errorf("sealvfs: sqlite has no default vfs")
	}
	name := "openbox-seal-" + keys.id
	cname, err := libc.CString(name)
	if err != nil {
		return "", err
	}
	at := libc.Xcalloc(tls, 1, libc.Tsize_t(unsafe.Sizeof(sqlite3.Tsqlite3_vfs{})))
	if at == 0 {
		libc.Xfree(tls, cname)
		return "", fmt.Errorf("sealvfs: out of memory")
	}
	table := vfsAt(at)
	*table = *vfsAt(real)
	table.FszOsFile += int32(fileHeader)
	table.FpNext = 0
	table.FzName = cname
	table.FpAppData = uintptr(len(registered))
	table.FxOpen = fp(sealOpen)
	r := &registration{name: name, keys: keys, real: real, table: at}
	next := append(append([]*registration(nil), registered...), r)
	registered = next
	view.Store(&next)
	if rc := sqlite3.Xsqlite3_vfs_register(tls, at, 0); rc != sqlite3.SQLITE_OK {
		return "", fmt.Errorf("sealvfs: register: %d", rc)
	}
	byKey[keys.id] = r
	return name, nil
}

func setMethods() {
	methods = sqlite3.Tsqlite3_io_methods{
		// Version 2 has the shared-memory calls a write-ahead log needs and
		// not the memory-mapped reads, which would bypass decryption.
		FiVersion:               2,
		FxClose:                 fp(sealClose),
		FxRead:                  fp(sealRead),
		FxWrite:                 fp(sealWrite),
		FxTruncate:              fp(sealTruncate),
		FxSync:                  fp(sealSync),
		FxFileSize:              fp(sealFileSize),
		FxLock:                  fp(sealLock),
		FxUnlock:                fp(sealUnlock),
		FxCheckReservedLock:     fp(sealCheckReservedLock),
		FxFileControl:           fp(sealFileControl),
		FxSectorSize:            fp(sealSectorSize),
		FxDeviceCharacteristics: fp(sealDeviceCharacteristics),
		FxShmMap:                fp(sealShmMap),
		FxShmLock:               fp(sealShmLock),
		FxShmBarrier:            fp(sealShmBarrier),
		FxShmUnmap:              fp(sealShmUnmap),
	}
}

func inner(pFile uintptr) uintptr { return pFile + fileHeader }

func innerMethods(pFile uintptr) *sqlite3.Tsqlite3_io_methods {
	return (*sqlite3.Tsqlite3_io_methods)(ptr((*sqlite3.Tsqlite3_file)(ptr(inner(pFile))).FpMethods))
}

func keysOf(pFile uintptr) *keySet {
	f := fileAt(pFile)
	return (*view.Load())[f.vfs].keys
}

func sealOpen(tls *libc.TLS, pVfs, zName, pFile uintptr, flags int32, pOutFlags uintptr) int32 {
	f := fileAt(pFile)
	*f = sealedFile{}
	index := vfsAt(pVfs).FpAppData
	r := (*view.Load())[index]
	open := fn[func(*libc.TLS, uintptr, uintptr, uintptr, int32, uintptr) int32](vfsAt(r.real).FxOpen)
	rc := open(tls, r.real, zName, inner(pFile), flags, pOutFlags)
	if (*sqlite3.Tsqlite3_file)(ptr(inner(pFile))).FpMethods == 0 {
		if rc == sqlite3.SQLITE_OK {
			rc = sqlite3.SQLITE_CANTOPEN
		}
		return rc
	}
	if rc != sqlite3.SQLITE_OK {
		// The file underneath asked to be closed even though it failed.
		fn[func(*libc.TLS, uintptr) int32](innerMethods(pFile).FxClose)(tls, inner(pFile))
		return rc
	}
	f.vfs = index
	switch {
	case zName == 0:
		// A file with no name is SQLite's scratch space: a statement
		// journal, a sort run, a temporary table. It is deleted when it is
		// closed and no other process ever opens it.
		if err := newScratchFile(pFile); err != nil {
			fn[func(*libc.TLS, uintptr) int32](innerMethods(pFile).FxClose)(tls, inner(pFile))
			return sqlite3.SQLITE_IOERR
		}
		f.kind = kindScratch
	case flags&sqlite3.SQLITE_OPEN_MAIN_DB != 0:
		f.kind = kindDatabase
	case flags&sqlite3.SQLITE_OPEN_WAL != 0:
		f.kind = kindWAL
	case flags&sqlite3.SQLITE_OPEN_MAIN_JOURNAL != 0:
		f.kind = kindJournal
	default:
		f.kind = kindOther
	}
	f.methods = uintptr(unsafe.Pointer(&methods))
	return sqlite3.SQLITE_OK
}

func sealClose(tls *libc.TLS, pFile uintptr) int32 {
	if fileAt(pFile).kind == kindScratch {
		scratchFiles.Delete(pFile)
	}
	return fn[func(*libc.TLS, uintptr) int32](innerMethods(pFile).FxClose)(tls, inner(pFile))
}

func innerRead(tls *libc.TLS, pFile, buf uintptr, amt int32, off int64) int32 {
	return fn[func(*libc.TLS, uintptr, uintptr, int32, int64) int32](innerMethods(pFile).FxRead)(tls, inner(pFile), buf, amt, off)
}

func innerSize(tls *libc.TLS, pFile uintptr) (int64, int32) {
	p := tls.Alloc(8)
	defer tls.Free(8)
	*(*int64)(ptr(p)) = 0
	rc := fn[func(*libc.TLS, uintptr, uintptr) int32](innerMethods(pFile).FxFileSize)(tls, inner(pFile), p)
	return *(*int64)(ptr(p)), rc
}

func bytesAt(p uintptr, n int64) []byte { return unsafe.Slice((*byte)(ptr(p)), n) }

// A unit is a run of a file that is encrypted as one piece under its own
// number. SQLite addresses the file by log; the bytes are stored at phys,
// padded to physLen where the cipher needs a longer run than SQLite wrote.
type unit struct {
	log, logLen   int64
	phys, physLen int64
	number        uint64
}

func (u unit) end() int64 { return u.log + u.logLen }

// sectorUnit is the unit of a database, a journal and a temporary file:
// sectors of SectorSize, stored where SQLite puts them.
func sectorUnit(off int64) unit {
	start := off &^ (SectorSize - 1)
	return unit{log: start, logLen: SectorSize, phys: start, physLen: SectorSize, number: uint64(start / SectorSize)}
}

// A write-ahead log is a 32-byte header and then frames: a 24-byte frame
// header and one page. SQLite writes and reads those three pieces whole, so
// each is a unit of its own, and a frame never shares a cipher block with
// its neighbour: appending a frame rewrites nothing a reader may be reading.
// A frame header is stored in 32 bytes, the cipher's block being 16.
const (
	walHeader      = 32
	walFrameHeader = 24
	walFrameStored = 32
)

func walUnit(off, page int64) unit {
	if off < walHeader {
		return unit{log: 0, logLen: walHeader, phys: 0, physLen: walHeader}
	}
	frame := (off - walHeader) / (walFrameHeader + page)
	log := walHeader + frame*(walFrameHeader+page)
	phys := walHeader + frame*(walFrameStored+page)
	if off-log < walFrameHeader {
		return unit{log: log, logLen: walFrameHeader, phys: phys, physLen: walFrameStored, number: uint64(2*frame + 1)}
	}
	return unit{log: log + walFrameHeader, logLen: page, phys: phys + walFrameStored, physLen: page, number: uint64(2*frame + 2)}
}

// walPageSize reads the page size from a log's plain header, or 0.
func walPageSize(header []byte) int64 {
	if len(header) < 12 {
		return 0
	}
	if magic := binary.BigEndian.Uint32(header); magic != 0x377f0682 && magic != 0x377f0683 {
		return 0
	}
	page := int64(binary.BigEndian.Uint32(header[8:]))
	if page < 512 || page > 65536 || page&(page-1) != 0 {
		return 0
	}
	return page
}

// walPage is the page size of the log behind pFile, or 0 while the log has
// no header this key reads. It cannot change while any connection holds the
// database, so a handle keeps the answer.
func walPage(tls *libc.TLS, pFile uintptr) int64 {
	f := fileAt(pFile)
	if f.page != 0 {
		return int64(f.page)
	}
	buf := takeScratch(tls, walHeader)
	if buf == 0 {
		return 0
	}
	defer giveScratch(tls, buf, walHeader)
	if innerRead(tls, pFile, buf, walHeader, 0) != sqlite3.SQLITE_OK {
		return 0
	}
	header := bytesAt(buf, walHeader)
	keysOf(pFile).ciphers[kindWAL].Decrypt(header, header, 0)
	page := walPageSize(header)
	f.page = uintptr(page)
	return page
}

// unitsOf returns how to find the unit at an offset of pFile. known is false
// for a log whose page size is not known yet: only its header is reachable.
func unitsOf(tls *libc.TLS, pFile uintptr, end int64) (at func(int64) unit, known bool) {
	if fileAt(pFile).kind != kindWAL {
		return sectorUnit, true
	}
	if end <= walHeader {
		return func(off int64) unit { return walUnit(off, 0) }, true
	}
	page := walPage(tls, pFile)
	if page == 0 {
		return nil, false
	}
	return func(off int64) unit { return walUnit(off, page) }, true
}

// Scratch buffers come from SQLite's allocator, where the driver can use
// them, and a few of the common size are kept for the next call.
const scratchSize = 3 * SectorSize

var (
	scratchMu   sync.Mutex
	scratchFree []uintptr
)

func takeScratch(tls *libc.TLS, n int64) uintptr {
	if n <= scratchSize {
		scratchMu.Lock()
		if last := len(scratchFree) - 1; last >= 0 {
			buf := scratchFree[last]
			scratchFree = scratchFree[:last]
			scratchMu.Unlock()
			return buf
		}
		scratchMu.Unlock()
		n = scratchSize
	}
	return libc.Xmalloc(tls, libc.Tsize_t(n))
}

func giveScratch(tls *libc.TLS, buf uintptr, n int64) {
	if n <= scratchSize {
		scratchMu.Lock()
		if len(scratchFree) < 16 {
			scratchFree = append(scratchFree, buf)
			scratchMu.Unlock()
			return
		}
		scratchMu.Unlock()
	}
	libc.Xfree(tls, buf)
}

// A scratch file is written in runs of any length at any offset, thousands
// of times a second, so it is not kept in units. It has a key of its own,
// made when it is opened and held only in memory, and is encrypted byte for
// byte in counter mode: nothing is read back to write, and nothing on disk
// can be decrypted once the file is closed.
const kindScratch = kinds

var (
	scratchFiles  sync.Map // pFile -> *scratchFile
	scratchOpened atomic.Int64
)

type scratchFile struct {
	block cipher.Block
	nonce [8]byte
}

func newScratchFile(pFile uintptr) error {
	var secret [40]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	block, err := aes.NewCipher(secret[:32])
	if err != nil {
		return err
	}
	s := &scratchFile{block: block}
	copy(s.nonce[:], secret[32:])
	clear(secret[:])
	scratchFiles.Store(pFile, s)
	scratchOpened.Add(1)
	return nil
}

// apply encrypts or decrypts data, which sits at off in the file.
func (s *scratchFile) apply(dst, src []byte, off int64) {
	var iv [aes.BlockSize]byte
	copy(iv[:], s.nonce[:])
	binary.BigEndian.PutUint64(iv[8:], uint64(off/aes.BlockSize))
	stream := cipher.NewCTR(s.block, iv[:])
	if skip := off % aes.BlockSize; skip != 0 {
		var lead [aes.BlockSize]byte
		stream.XORKeyStream(lead[:skip], lead[:skip])
	}
	stream.XORKeyStream(dst, src)
}

func scratchOf(pFile uintptr) *scratchFile {
	s, _ := scratchFiles.Load(pFile)
	return s.(*scratchFile)
}

func scratchRead(tls *libc.TLS, pFile, zBuf uintptr, amt int32, off int64) int32 {
	rc := innerRead(tls, pFile, zBuf, amt, off)
	have := int64(amt)
	switch rc {
	case sqlite3.SQLITE_OK:
	case sqlite3.SQLITE_IOERR_SHORT_READ:
		size, src := innerSize(tls, pFile)
		if src != sqlite3.SQLITE_OK {
			return src
		}
		have = min(max(size-off, 0), int64(amt))
	default:
		return rc
	}
	data := bytesAt(zBuf, int64(amt))
	scratchOf(pFile).apply(data[:have], data[:have], off)
	clear(data[have:])
	return rc
}

func scratchWrite(tls *libc.TLS, pFile, zBuf uintptr, amt int32, off int64) int32 {
	buf := takeScratch(tls, int64(amt))
	if buf == 0 {
		return sqlite3.SQLITE_NOMEM
	}
	defer giveScratch(tls, buf, int64(amt))
	scratchOf(pFile).apply(bytesAt(buf, int64(amt)), bytesAt(zBuf, int64(amt)), off)
	return fn[func(*libc.TLS, uintptr, uintptr, int32, int64) int32](innerMethods(pFile).FxWrite)(tls, inner(pFile), buf, amt, off)
}

func sealRead(tls *libc.TLS, pFile, zBuf uintptr, amt int32, off int64) int32 {
	if amt <= 0 {
		return sqlite3.SQLITE_OK
	}
	if fileAt(pFile).kind == kindScratch {
		return scratchRead(tls, pFile, zBuf, amt, off)
	}
	end := off + int64(amt)
	out := bytesAt(zBuf, int64(amt))
	at, known := unitsOf(tls, pFile, end)
	if !known {
		clear(out)
		return sqlite3.SQLITE_IOERR_SHORT_READ
	}
	cipher := keysOf(pFile).ciphers[fileAt(pFile).kind]
	first, last := at(off), at(end-1)
	start, length := first.phys, last.phys+last.physLen-first.phys
	// A read of whole units stored at their own length decrypts in place.
	direct := off == first.log && end == last.end() && length == int64(amt)
	buf := zBuf
	if !direct {
		if buf = takeScratch(tls, length); buf == 0 {
			return sqlite3.SQLITE_NOMEM
		}
		defer giveScratch(tls, buf, length)
	}
	valid := length
	switch rc := innerRead(tls, pFile, buf, int32(length), start); rc {
	case sqlite3.SQLITE_OK:
	case sqlite3.SQLITE_IOERR_SHORT_READ:
		size, rc := innerSize(tls, pFile)
		if rc != sqlite3.SQLITE_OK {
			return rc
		}
		valid = min(max(size-start, 0), length)
	default:
		return rc
	}
	stored := bytesAt(buf, length)
	short := false
	for u := first; ; u = at(u.end()) {
		piece := stored[u.phys-start : u.phys-start+u.physLen]
		if u.phys-start+u.physLen <= valid {
			cipher.Decrypt(piece, piece, u.number)
		} else {
			// A unit that is not all there was never finished.
			clear(piece)
			short = true
		}
		if !direct {
			from, to := max(off, u.log), min(end, u.end())
			copy(out[from-off:to-off], piece[from-u.log:])
		}
		if u.end() >= end {
			break
		}
	}
	if short {
		return sqlite3.SQLITE_IOERR_SHORT_READ
	}
	return sqlite3.SQLITE_OK
}

func sealWrite(tls *libc.TLS, pFile, zBuf uintptr, amt int32, off int64) int32 {
	if amt <= 0 {
		return sqlite3.SQLITE_OK
	}
	f := fileAt(pFile)
	if f.kind == kindScratch {
		return scratchWrite(tls, pFile, zBuf, amt, off)
	}
	end := off + int64(amt)
	in := bytesAt(zBuf, int64(amt))
	if f.kind == kindWAL && off == 0 {
		// A new header can start a log with another page size.
		f.page = uintptr(walPageSize(in))
	}
	at, known := unitsOf(tls, pFile, end)
	if !known {
		return sqlite3.SQLITE_IOERR_WRITE
	}
	cipher := keysOf(pFile).ciphers[f.kind]
	first, last := at(off), at(end-1)
	start, length := first.phys, last.phys+last.physLen-first.phys
	buf := takeScratch(tls, length)
	if buf == 0 {
		return sqlite3.SQLITE_NOMEM
	}
	defer giveScratch(tls, buf, length)
	stored := bytesAt(buf, length)
	for u := first; ; u = at(u.end()) {
		piece := stored[u.phys-start : u.phys-start+u.physLen]
		if off <= u.log && end >= u.end() {
			clear(piece[u.logLen:])
		} else {
			// A write of part of a unit keeps the rest of it: the unit is
			// read, changed and written back whole.
			switch rc := innerRead(tls, pFile, buf+uintptr(u.phys-start), int32(u.physLen), u.phys); rc {
			case sqlite3.SQLITE_OK:
				cipher.Decrypt(piece, piece, u.number)
			case sqlite3.SQLITE_IOERR_SHORT_READ:
				clear(piece)
			default:
				return rc
			}
		}
		from, to := max(off, u.log), min(end, u.end())
		copy(piece[from-u.log:], in[from-off:to-off])
		cipher.Encrypt(piece, piece, u.number)
		if u.end() >= end {
			break
		}
	}
	return fn[func(*libc.TLS, uintptr, uintptr, int32, int64) int32](innerMethods(pFile).FxWrite)(tls, inner(pFile), buf, int32(length), start)
}

// sealTruncate keeps whole units: the part of the last one past size stays,
// and SQLite ignores what is past its own end.
func sealTruncate(tls *libc.TLS, pFile uintptr, size int64) int32 {
	if size > 0 && fileAt(pFile).kind != kindScratch {
		if at, known := unitsOf(tls, pFile, size); known {
			last := at(size - 1)
			size = last.phys + last.physLen
			if fileAt(pFile).kind == kindWAL && last.number%2 == 1 {
				// Never a frame header without its page.
				size += int64(fileAt(pFile).page)
			}
		}
	}
	return fn[func(*libc.TLS, uintptr, int64) int32](innerMethods(pFile).FxTruncate)(tls, inner(pFile), size)
}

func sealSync(tls *libc.TLS, pFile uintptr, flags int32) int32 {
	return fn[func(*libc.TLS, uintptr, int32) int32](innerMethods(pFile).FxSync)(tls, inner(pFile), flags)
}

// sealFileSize is the size SQLite would see had it written the file itself.
// Only a log differs: each stored frame is 8 bytes longer than SQLite's.
func sealFileSize(tls *libc.TLS, pFile, pSize uintptr) int32 {
	rc := fn[func(*libc.TLS, uintptr, uintptr) int32](innerMethods(pFile).FxFileSize)(tls, inner(pFile), pSize)
	if rc != sqlite3.SQLITE_OK || fileAt(pFile).kind != kindWAL {
		return rc
	}
	size := (*int64)(ptr(pSize))
	if *size <= walHeader {
		return rc
	}
	page := walPage(tls, pFile)
	if page == 0 {
		return rc
	}
	frames, rest := (*size-walHeader)/(walFrameStored+page), (*size-walHeader)%(walFrameStored+page)
	if rest >= walFrameStored {
		rest -= walFrameStored - walFrameHeader
	} else if rest >= walFrameHeader {
		rest = walFrameHeader - 1
	}
	*size = walHeader + frames*(walFrameHeader+page) + rest
	return rc
}

func sealLock(tls *libc.TLS, pFile uintptr, level int32) int32 {
	return fn[func(*libc.TLS, uintptr, int32) int32](innerMethods(pFile).FxLock)(tls, inner(pFile), level)
}

func sealUnlock(tls *libc.TLS, pFile uintptr, level int32) int32 {
	return fn[func(*libc.TLS, uintptr, int32) int32](innerMethods(pFile).FxUnlock)(tls, inner(pFile), level)
}

func sealCheckReservedLock(tls *libc.TLS, pFile, pOut uintptr) int32 {
	return fn[func(*libc.TLS, uintptr, uintptr) int32](innerMethods(pFile).FxCheckReservedLock)(tls, inner(pFile), pOut)
}

func sealFileControl(tls *libc.TLS, pFile uintptr, op int32, pArg uintptr) int32 {
	return fn[func(*libc.TLS, uintptr, int32, uintptr) int32](innerMethods(pFile).FxFileControl)(tls, inner(pFile), op, pArg)
}

func sealSectorSize(tls *libc.TLS, pFile uintptr) int32 {
	return fn[func(*libc.TLS, uintptr) int32](innerMethods(pFile).FxSectorSize)(tls, inner(pFile))
}

func sealDeviceCharacteristics(tls *libc.TLS, pFile uintptr) int32 {
	return fn[func(*libc.TLS, uintptr) int32](innerMethods(pFile).FxDeviceCharacteristics)(tls, inner(pFile))
}

func sealShmMap(tls *libc.TLS, pFile uintptr, page, size, extend int32, pp uintptr) int32 {
	return fn[func(*libc.TLS, uintptr, int32, int32, int32, uintptr) int32](innerMethods(pFile).FxShmMap)(tls, inner(pFile), page, size, extend, pp)
}

func sealShmLock(tls *libc.TLS, pFile uintptr, offset, n, flags int32) int32 {
	return fn[func(*libc.TLS, uintptr, int32, int32, int32) int32](innerMethods(pFile).FxShmLock)(tls, inner(pFile), offset, n, flags)
}

func sealShmBarrier(tls *libc.TLS, pFile uintptr) {
	fn[func(*libc.TLS, uintptr)](innerMethods(pFile).FxShmBarrier)(tls, inner(pFile))
}

func sealShmUnmap(tls *libc.TLS, pFile uintptr, remove int32) int32 {
	return fn[func(*libc.TLS, uintptr, int32) int32](innerMethods(pFile).FxShmUnmap)(tls, inner(pFile), remove)
}
