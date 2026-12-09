// Package squashfs is a minimal, bounded SquashFS 4.0 reader and writer for
// xz-compressed images.
//
// The reader verifies and repacks images without trusting them: the image is
// hostile data, every on-disk size is bounded before use, and anything outside
// the supported subset (devices, fifos, sockets, xattrs, other compressors) is
// rejected. Walk and ReadFile accept directories and regular files only;
// WalkAll also reports symbolic links, with a bounded target length.
//
// The writer (writer.go) produces images the TC002 kernel can mount.
package squashfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/ulikunitz/xz"
)

var (
	// ErrCorrupt: the image is malformed or truncated.
	ErrCorrupt = errors.New("squashfs: corrupt image")
	// ErrUnsupported: the image uses a feature outside the supported subset.
	ErrUnsupported = errors.New("squashfs: unsupported feature")
	// ErrBound: a size, count or depth bound was exceeded.
	ErrBound = errors.New("squashfs: bound exceeded")
	// ErrNotFound: the path does not exist or is not a regular file.
	ErrNotFound = errors.New("squashfs: file not found")
)

const (
	magic               = 0x73717368
	superblockSize      = 96
	compressionXZ       = 4
	metaBlockMax        = 8192
	maxMetaTable        = 32 << 20 // decompressed bytes per metadata table
	maxFragments        = 1 << 16
	maxEntries          = 8192 // entries in the whole tree
	maxDepth            = 16
	maxNameLen          = 255
	maxSymlinkLen       = 4095 // PATH_MAX less the terminating NUL
	maxFileSize         = 64 << 20
	maxTotalBytes       = 64 << 20 // file bytes returned over the life of an FS
	maxFragCache        = 32 << 20
	noFragment          = 0xffffffff
	noXattr             = 0xffffffff
	fragEntriesPerBlock = metaBlockMax / 16
	maxDirRun           = 256
	inodeDir            = 1
	inodeFile           = 2
	inodeSymlink        = 3
	inodeExtDir         = 8
	inodeExtFile        = 9
	inodeExtSymlink     = 10
	maxIDs              = 1 << 16 // the superblock count is 16 bits
	metaStoredFlag      = 0x8000
	dataStoredFlag      = 1 << 24
)

// FS is an opened image. It is not safe for concurrent use.
type FS struct {
	data      []byte
	blockSize uint32
	rootRef   uint64
	modTime   uint32
	idCount   uint16
	idStart   uint64
	ids       []uint32 // loaded by WalkAll
	inodes    metaTable
	dirs      metaTable
	frags     []fragEntry
	fragCache map[uint32][]byte
	cacheSize int
	total     int64
}

type fragEntry struct {
	start uint64
	size  uint32
}

// metaTable is a flattened run of metadata blocks. index maps a block's
// compressed offset (relative to the table start) to its offset in buf.
type metaTable struct {
	buf   []byte
	index map[uint64]int
}

func (t *metaTable) at(block, off uint64) (int, error) {
	base, ok := t.index[block]
	if !ok || off >= metaBlockMax {
		return 0, fmt.Errorf("%w: bad metadata reference", ErrCorrupt)
	}
	pos := base + int(off)
	if pos > len(t.buf) {
		return 0, fmt.Errorf("%w: metadata reference out of range", ErrCorrupt)
	}
	return pos, nil
}

type inodeKind uint8

const (
	kindDir inodeKind = iota
	kindFile
	kindLink
)

type inode struct {
	kind      inodeKind
	perm      fs.FileMode
	mode      uint16 // permission, setuid, setgid and sticky bits as stored
	uidIdx    uint16
	gidIdx    uint16
	mtime     uint32
	target    string // symlinks
	dirBlock  uint32
	dirOffset uint16
	dirSize   uint32 // listing size as stored (includes 3 bytes)
	fileSize  uint64
	blocks    uint64
	fragIdx   uint32
	fragOff   uint32
	sizesPos  int // position of the block size list in inodes.buf
}

// Open validates the superblock and loads the metadata tables.
func Open(data []byte) (f *FS, err error) {
	defer recoverCorrupt(&err)
	if len(data) < superblockSize {
		return nil, fmt.Errorf("%w: shorter than a superblock", ErrCorrupt)
	}
	sb := data[:superblockSize]
	le := binary.LittleEndian
	if le.Uint32(sb[0:]) != magic {
		return nil, fmt.Errorf("%w: bad magic", ErrCorrupt)
	}
	if maj, min := le.Uint16(sb[28:]), le.Uint16(sb[30:]); maj != 4 || min != 0 {
		return nil, fmt.Errorf("%w: version %d.%d", ErrUnsupported, maj, min)
	}
	if c := le.Uint16(sb[20:]); c != compressionXZ {
		return nil, fmt.Errorf("%w: compression id %d (only xz is supported)", ErrUnsupported, c)
	}
	bs := le.Uint32(sb[12:])
	log := le.Uint16(sb[22:])
	if bs < 4096 || bs > 1<<20 || bs&(bs-1) != 0 || log > 20 || uint32(1)<<log != bs {
		return nil, fmt.Errorf("%w: block size %d", ErrCorrupt, bs)
	}
	fragments := le.Uint32(sb[16:])
	if fragments > maxFragments {
		return nil, fmt.Errorf("%w: %d fragments", ErrBound, fragments)
	}
	used := le.Uint64(sb[40:])
	if used > uint64(len(data)) || used < superblockSize {
		return nil, fmt.Errorf("%w: image shorter than its recorded size", ErrCorrupt)
	}
	f = &FS{data: data[:used], blockSize: bs, rootRef: le.Uint64(sb[32:]), fragCache: map[uint32][]byte{},
		modTime: le.Uint32(sb[8:]), idCount: le.Uint16(sb[26:]), idStart: le.Uint64(sb[48:])}

	idTable, xattrTable := le.Uint64(sb[48:]), le.Uint64(sb[56:])
	inodeStart, dirStart := le.Uint64(sb[64:]), le.Uint64(sb[72:])
	fragStart, lookupStart := le.Uint64(sb[80:]), le.Uint64(sb[88:])
	starts := []uint64{idTable, xattrTable, inodeStart, dirStart, fragStart, lookupStart, used}
	endOf := func(start uint64) uint64 {
		end := used
		for _, s := range starts {
			if s > start && s < end {
				end = s
			}
		}
		return end
	}
	if inodeStart >= used || dirStart >= used || inodeStart < superblockSize || dirStart < superblockSize {
		return nil, fmt.Errorf("%w: table offsets", ErrCorrupt)
	}
	if f.inodes, err = f.readTable(inodeStart, endOf(inodeStart)); err != nil {
		return nil, fmt.Errorf("inode table: %w", err)
	}
	if f.dirs, err = f.readTable(dirStart, endOf(dirStart)); err != nil {
		return nil, fmt.Errorf("directory table: %w", err)
	}
	if fragments > 0 {
		if f.frags, err = f.readFragTable(fragStart, fragments); err != nil {
			return nil, fmt.Errorf("fragment table: %w", err)
		}
	}
	return f, nil
}

func recoverCorrupt(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: %v", ErrCorrupt, r)
	}
}

// readMeta decodes the metadata block at pos and returns it with the position
// of the next block.
func (f *FS) readMeta(pos uint64) ([]byte, uint64, error) {
	if pos > uint64(len(f.data)) || uint64(len(f.data))-pos < 2 {
		return nil, 0, fmt.Errorf("%w: metadata block past end", ErrCorrupt)
	}
	hdr := binary.LittleEndian.Uint16(f.data[pos:])
	size := uint64(hdr & 0x7fff)
	if size == 0 || size > metaBlockMax {
		return nil, 0, fmt.Errorf("%w: metadata block size %d", ErrCorrupt, size)
	}
	start := pos + 2
	if start+size > uint64(len(f.data)) {
		return nil, 0, fmt.Errorf("%w: metadata block past end", ErrCorrupt)
	}
	raw := f.data[start : start+size]
	if hdr&metaStoredFlag != 0 {
		return raw, start + size, nil
	}
	out, err := inflate(raw, metaBlockMax, false)
	if err != nil {
		return nil, 0, err
	}
	return out, start + size, nil
}

func (f *FS) readTable(start, end uint64) (metaTable, error) {
	t := metaTable{index: map[uint64]int{}}
	for pos := start; pos < end; {
		block, next, err := f.readMeta(pos)
		if err != nil {
			return t, err
		}
		if len(t.buf)+len(block) > maxMetaTable {
			return t, fmt.Errorf("%w: metadata table", ErrBound)
		}
		t.index[pos-start] = len(t.buf)
		t.buf = append(t.buf, block...)
		pos = next
	}
	return t, nil
}

func (f *FS) readFragTable(start uint64, count uint32) ([]fragEntry, error) {
	blocks := (uint64(count) + fragEntriesPerBlock - 1) / fragEntriesPerBlock
	if start > uint64(len(f.data)) || blocks*8 > uint64(len(f.data))-start {
		return nil, fmt.Errorf("%w: fragment index past end", ErrCorrupt)
	}
	var raw []byte
	for i := uint64(0); i < blocks; i++ {
		ptr := binary.LittleEndian.Uint64(f.data[start+i*8:])
		block, _, err := f.readMeta(ptr)
		if err != nil {
			return nil, err
		}
		raw = append(raw, block...)
	}
	if uint64(len(raw)) < uint64(count)*16 {
		return nil, fmt.Errorf("%w: fragment table too short", ErrCorrupt)
	}
	out := make([]fragEntry, count)
	for i := range out {
		out[i] = fragEntry{
			start: binary.LittleEndian.Uint64(raw[i*16:]),
			size:  binary.LittleEndian.Uint32(raw[i*16+8:]),
		}
	}
	return out, nil
}

// inflate decodes one xz stream into at most max bytes. When exact is true the
// output must be exactly max bytes.
func inflate(raw []byte, max int, exact bool) ([]byte, error) {
	r, err := xz.ReaderConfig{SingleStream: true}.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: xz header: %v", ErrCorrupt, err)
	}
	out, err := io.ReadAll(io.LimitReader(r, int64(max)+1))
	if err != nil {
		return nil, fmt.Errorf("%w: xz data: %v", ErrCorrupt, err)
	}
	if len(out) > max || (exact && len(out) != max) {
		return nil, fmt.Errorf("%w: block decompresses to %d bytes, want %d", ErrCorrupt, len(out), max)
	}
	return out, nil
}

func (f *FS) loadInode(ref uint64) (*inode, error) {
	pos, err := f.inodes.at(ref>>16, ref&0xffff)
	if err != nil {
		return nil, err
	}
	b := f.inodes.buf
	need := func(n int) error {
		if pos+n > len(b) {
			return fmt.Errorf("%w: inode past end of table", ErrCorrupt)
		}
		return nil
	}
	if err := need(16); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	typ, mode := le.Uint16(b[pos:]), le.Uint16(b[pos+2:])
	in := &inode{perm: fs.FileMode(mode & 0o777), mode: mode & 0o7777,
		uidIdx: le.Uint16(b[pos+4:]), gidIdx: le.Uint16(b[pos+6:]), mtime: le.Uint32(b[pos+8:])}
	p := pos + 16
	switch typ {
	case inodeSymlink, inodeExtSymlink:
		if err := need(16 + 8); err != nil {
			return nil, err
		}
		size := le.Uint32(b[p+4:])
		if size == 0 || size > maxSymlinkLen {
			return nil, fmt.Errorf("%w: symlink target of %d bytes", ErrBound, size)
		}
		n := int(size)
		if err := need(16 + 8 + n); err != nil {
			return nil, err
		}
		if typ == inodeExtSymlink {
			if err := need(16 + 8 + n + 4); err != nil {
				return nil, err
			}
			if le.Uint32(b[p+8+n:]) != noXattr {
				return nil, fmt.Errorf("%w: extended attributes", ErrUnsupported)
			}
		}
		target := string(b[p+8 : p+8+n])
		if strings.IndexByte(target, 0) >= 0 {
			return nil, fmt.Errorf("%w: symlink target contains NUL", ErrCorrupt)
		}
		in.kind, in.target = kindLink, target
	case inodeDir:
		if err := need(16 + 16); err != nil {
			return nil, err
		}
		in.dirBlock, in.dirSize, in.dirOffset = le.Uint32(b[p:]), uint32(le.Uint16(b[p+8:])), le.Uint16(b[p+10:])
	case inodeExtDir:
		if err := need(16 + 24); err != nil {
			return nil, err
		}
		if le.Uint32(b[p+20:]) != noXattr {
			return nil, fmt.Errorf("%w: extended attributes", ErrUnsupported)
		}
		in.dirSize, in.dirBlock, in.dirOffset = le.Uint32(b[p+4:]), le.Uint32(b[p+8:]), le.Uint16(b[p+18:])
	case inodeFile:
		if err := need(16 + 16); err != nil {
			return nil, err
		}
		in.kind = kindFile
		in.blocks, in.fragIdx, in.fragOff = uint64(le.Uint32(b[p:])), le.Uint32(b[p+4:]), le.Uint32(b[p+8:])
		in.fileSize = uint64(le.Uint32(b[p+12:]))
		in.sizesPos = p + 16
	case inodeExtFile:
		if err := need(16 + 40); err != nil {
			return nil, err
		}
		if le.Uint32(b[p+36:]) != noXattr {
			return nil, fmt.Errorf("%w: extended attributes", ErrUnsupported)
		}
		in.kind = kindFile
		in.blocks, in.fileSize = le.Uint64(b[p:]), le.Uint64(b[p+8:])
		in.fragIdx, in.fragOff = le.Uint32(b[p+28:]), le.Uint32(b[p+32:])
		in.sizesPos = p + 40
	default:
		return nil, fmt.Errorf("%w: inode type %d (only regular files, directories and symlinks are allowed)", ErrUnsupported, typ)
	}
	return in, nil
}

type dirEntry struct {
	name string
	ref  uint64
}

func (f *FS) readDir(in *inode) ([]dirEntry, error) {
	if in.dirSize < 3 {
		return nil, fmt.Errorf("%w: directory size", ErrCorrupt)
	}
	pos, err := f.dirs.at(uint64(in.dirBlock), uint64(in.dirOffset))
	if err != nil {
		return nil, err
	}
	n := int(in.dirSize - 3)
	b := f.dirs.buf
	if n > len(b)-pos {
		return nil, fmt.Errorf("%w: directory listing past end of table", ErrCorrupt)
	}
	b = b[pos : pos+n]
	le := binary.LittleEndian
	var out []dirEntry
	seen := map[string]bool{}
	for len(b) > 0 {
		if len(b) < 12 {
			return nil, fmt.Errorf("%w: truncated directory header", ErrCorrupt)
		}
		count, start := int(le.Uint32(b))+1, uint64(le.Uint32(b[4:]))
		b = b[12:]
		if count > maxDirRun {
			return nil, fmt.Errorf("%w: directory run of %d entries", ErrCorrupt, count)
		}
		for ; count > 0; count-- {
			if len(b) < 8 {
				return nil, fmt.Errorf("%w: truncated directory entry", ErrCorrupt)
			}
			off, nameLen := uint64(le.Uint16(b)), int(le.Uint16(b[6:]))+1
			if nameLen > maxNameLen || len(b) < 8+nameLen {
				return nil, fmt.Errorf("%w: directory entry name", ErrCorrupt)
			}
			name := string(b[8 : 8+nameLen])
			b = b[8+nameLen:]
			if name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || seen[name] {
				return nil, fmt.Errorf("%w: bad or duplicate entry name %q", ErrCorrupt, name)
			}
			seen[name] = true
			if len(out) >= maxEntries {
				return nil, fmt.Errorf("%w: more than %d entries in a directory", ErrBound, maxEntries)
			}
			out = append(out, dirEntry{name: name, ref: start<<16 | off})
		}
	}
	return out, nil
}

// Walk visits every entry below the root depth-first in stored (sorted) order.
// Paths are slash-separated and relative; the root itself is not visited.
// Entries other than directories and regular files fail the walk with
// ErrUnsupported before fn sees them. Directories carry fs.ModeDir.
func (f *FS) Walk(fn func(path string, mode fs.FileMode, size int64) error) (err error) {
	defer recoverCorrupt(&err)
	return f.walk(func(p string, in *inode) error {
		switch in.kind {
		case kindFile:
			return fn(p, in.perm, int64(in.fileSize))
		case kindDir:
			return fn(p, in.perm|fs.ModeDir, 0)
		}
		return fmt.Errorf("%w: %s is a symlink (only regular files and directories are allowed)", ErrUnsupported, p)
	})
}

// Entry describes one inode reported by WalkAll.
type Entry struct {
	Path string
	// Mode carries fs.ModeDir or fs.ModeSymlink for those types, the
	// permission bits, and fs.ModeSetuid, fs.ModeSetgid and fs.ModeSticky.
	Mode     fs.FileMode
	UID, GID uint32
	ModTime  uint32 // seconds since the Unix epoch
	Size     int64  // regular files
	Target   string // symlinks
}

// ModeFromUnix converts stored permission, setuid, setgid and sticky bits.
func ModeFromUnix(bits uint16) fs.FileMode {
	m := fs.FileMode(bits & 0o777)
	if bits&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if bits&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if bits&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

// unixMode is the inverse of ModeFromUnix for the permission part of m.
func unixMode(m fs.FileMode) uint16 {
	bits := uint16(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// ModTime is the image's creation time from the superblock.
func (f *FS) ModTime() uint32 { return f.modTime }

// WalkAll is Walk with symlinks, ownership and modification times. The root
// itself is reported first with the path ".".
func (f *FS) WalkAll(fn func(Entry) error) (err error) {
	defer recoverCorrupt(&err)
	if err := f.loadIDs(); err != nil {
		return fmt.Errorf("id table: %w", err)
	}
	entry := func(p string, in *inode) (Entry, error) {
		if int(in.uidIdx) >= len(f.ids) || int(in.gidIdx) >= len(f.ids) {
			return Entry{}, fmt.Errorf("%w: %s has an owner index past the id table", ErrCorrupt, p)
		}
		e := Entry{Path: p, Mode: ModeFromUnix(in.mode), UID: f.ids[in.uidIdx], GID: f.ids[in.gidIdx], ModTime: in.mtime}
		switch in.kind {
		case kindDir:
			e.Mode |= fs.ModeDir
		case kindLink:
			e.Mode |= fs.ModeSymlink
			e.Target = in.target
		case kindFile:
			e.Size = int64(in.fileSize)
		}
		return e, nil
	}
	root, err := f.loadInode(f.rootRef)
	if err != nil {
		return err
	}
	if root.kind != kindDir {
		return fmt.Errorf("%w: root is not a directory", ErrCorrupt)
	}
	e, err := entry(".", root)
	if err != nil {
		return err
	}
	if err := fn(e); err != nil {
		return err
	}
	return f.walk(func(p string, in *inode) error {
		e, err := entry(p, in)
		if err != nil {
			return err
		}
		return fn(e)
	})
}

// loadIDs reads the uid/gid table: an index of metadata block pointers at
// idStart, each block holding up to 2048 little-endian 32-bit ids.
func (f *FS) loadIDs() error {
	if f.ids != nil {
		return nil
	}
	n := uint64(f.idCount)
	if n == 0 {
		return fmt.Errorf("%w: no ids", ErrCorrupt)
	}
	blocks := (n*4 + metaBlockMax - 1) / metaBlockMax
	if f.idStart > uint64(len(f.data)) || blocks*8 > uint64(len(f.data))-f.idStart {
		return fmt.Errorf("%w: id index past end", ErrCorrupt)
	}
	var raw []byte
	for i := uint64(0); i < blocks; i++ {
		block, _, err := f.readMeta(binary.LittleEndian.Uint64(f.data[f.idStart+i*8:]))
		if err != nil {
			return err
		}
		raw = append(raw, block...)
	}
	if uint64(len(raw)) < n*4 {
		return fmt.Errorf("%w: id table too short", ErrCorrupt)
	}
	ids := make([]uint32, n)
	for i := range ids {
		ids[i] = binary.LittleEndian.Uint32(raw[i*4:])
	}
	f.ids = ids
	return nil
}

// walk visits every inode below the root depth-first in stored order.
func (f *FS) walk(fn func(path string, in *inode) error) error {
	root, err := f.loadInode(f.rootRef)
	if err != nil {
		return err
	}
	if root.kind != kindDir {
		return fmt.Errorf("%w: root is not a directory", ErrCorrupt)
	}
	count := 0
	var walk func(dir *inode, prefix string, depth int) error
	walk = func(dir *inode, prefix string, depth int) error {
		if depth > maxDepth {
			return fmt.Errorf("%w: path deeper than %d", ErrBound, maxDepth)
		}
		entries, err := f.readDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if count++; count > maxEntries {
				return fmt.Errorf("%w: more than %d entries", ErrBound, maxEntries)
			}
			in, err := f.loadInode(e.ref)
			if err != nil {
				return fmt.Errorf("%s%s: %w", prefix, e.name, err)
			}
			p := prefix + e.name
			if in.kind == kindFile && in.fileSize > maxFileSize {
				return fmt.Errorf("%w: %s is %d bytes", ErrBound, p, in.fileSize)
			}
			if err := fn(p, in); err != nil {
				return err
			}
			if in.kind == kindDir {
				if err := walk(in, p+"/", depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(root, "", 1)
}

// ReadFile returns the content of the regular file at the slash-separated path.
func (f *FS) ReadFile(path string) (data []byte, err error) {
	defer recoverCorrupt(&err)
	in, err := f.loadInode(f.rootRef)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(path, "/")
	if len(parts) > maxDepth {
		return nil, fmt.Errorf("%w: path deeper than %d", ErrBound, maxDepth)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || in.kind != kindDir {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, path)
		}
		entries, err := f.readDir(in)
		if err != nil {
			return nil, err
		}
		found := false
		for _, e := range entries {
			if e.name == part {
				if in, err = f.loadInode(e.ref); err != nil {
					return nil, err
				}
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, path)
		}
	}
	if in.kind != kindFile {
		return nil, fmt.Errorf("%w: %q is not a regular file", ErrNotFound, path)
	}
	return f.readContent(in)
}

func (f *FS) readContent(in *inode) ([]byte, error) {
	if in.fileSize > maxFileSize {
		return nil, fmt.Errorf("%w: file of %d bytes", ErrBound, in.fileSize)
	}
	if f.total += int64(in.fileSize); f.total > maxTotalBytes {
		return nil, fmt.Errorf("%w: more than %d bytes read", ErrBound, maxTotalBytes)
	}
	bs := uint64(f.blockSize)
	nblocks := in.fileSize / bs
	tail := in.fileSize % bs
	hasFrag := in.fragIdx != noFragment
	if !hasFrag && tail > 0 {
		nblocks++
	}
	if hasFrag && tail == 0 {
		return nil, fmt.Errorf("%w: fragment reference without a tail", ErrCorrupt)
	}
	if uint64(in.sizesPos)+nblocks*4 > uint64(len(f.inodes.buf)) {
		return nil, fmt.Errorf("%w: block list past end of inode table", ErrCorrupt)
	}
	out := make([]byte, 0, in.fileSize)
	pos := in.blocks
	for i := uint64(0); i < nblocks; i++ {
		word := binary.LittleEndian.Uint32(f.inodes.buf[in.sizesPos+int(i)*4:])
		want := bs
		if rem := in.fileSize - uint64(len(out)); rem < want {
			want = rem
		}
		size := uint64(word & 0xffffff)
		switch {
		case size == 0: // sparse block
			out = append(out, make([]byte, want)...)
		case word&dataStoredFlag != 0:
			if size != want {
				return nil, fmt.Errorf("%w: stored block of %d bytes, want %d", ErrCorrupt, size, want)
			}
			raw, err := f.span(pos, size)
			if err != nil {
				return nil, err
			}
			out = append(out, raw...)
		default:
			raw, err := f.span(pos, size)
			if err != nil {
				return nil, err
			}
			dec, err := inflate(raw, int(want), true)
			if err != nil {
				return nil, err
			}
			out = append(out, dec...)
		}
		pos += size
	}
	if hasFrag {
		frag, err := f.fragment(in.fragIdx)
		if err != nil {
			return nil, err
		}
		if uint64(in.fragOff)+tail > uint64(len(frag)) {
			return nil, fmt.Errorf("%w: fragment tail out of range", ErrCorrupt)
		}
		out = append(out, frag[in.fragOff:uint64(in.fragOff)+tail]...)
	}
	if uint64(len(out)) != in.fileSize {
		return nil, fmt.Errorf("%w: file content is %d bytes, want %d", ErrCorrupt, len(out), in.fileSize)
	}
	return out, nil
}

func (f *FS) span(pos, size uint64) ([]byte, error) {
	if pos > uint64(len(f.data)) || size > uint64(len(f.data))-pos {
		return nil, fmt.Errorf("%w: data block past end of image", ErrCorrupt)
	}
	return f.data[pos : pos+size], nil
}

func (f *FS) fragment(idx uint32) ([]byte, error) {
	if b, ok := f.fragCache[idx]; ok {
		return b, nil
	}
	if int(idx) >= len(f.frags) {
		return nil, fmt.Errorf("%w: fragment index %d", ErrCorrupt, idx)
	}
	e := f.frags[idx]
	size := uint64(e.size & 0xffffff)
	if size == 0 {
		return nil, fmt.Errorf("%w: empty fragment block", ErrCorrupt)
	}
	raw, err := f.span(e.start, size)
	if err != nil {
		return nil, err
	}
	var dec []byte
	if e.size&dataStoredFlag != 0 {
		if size > uint64(f.blockSize) {
			return nil, fmt.Errorf("%w: fragment block of %d bytes", ErrCorrupt, size)
		}
		dec = raw
	} else if dec, err = inflate(raw, int(f.blockSize), false); err != nil {
		return nil, err
	}
	if f.cacheSize+len(dec) <= maxFragCache {
		f.fragCache[idx] = dec
		f.cacheSize += len(dec)
	}
	return dec, nil
}
