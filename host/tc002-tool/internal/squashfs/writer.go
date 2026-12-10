package squashfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/ulikunitz/xz"
)

// Kernel compatibility of written images.
//
// The TC002 mounts res with the Linux squashfs driver and its in-kernel xz
// decoder (lib/xz, XZ_PREALLOC mode). That decoder is much narrower than
// liblzma, so every choice below is deliberate:
//
//   - Each data block, fragment block and metadata block is one complete xz
//     stream with a single LZMA2 filter and no BCJ filter, matching a superblock
//     without a compressor-options block (flag 0x0400 clear).
//   - The stream check is CRC32. The kernel verifies CRC32 or none; CRC64 and
//     SHA-256 (ulikunitz/xz defaults to CRC64) fail the read.
//   - The LZMA2 dictionary is exactly BlockSize (128 KiB). Without compressor
//     options the kernel preallocates a dictionary of max(block size, 8 KiB)
//     and refuses any stream that declares a larger one.
//   - A block whose xz stream is not smaller than its input is stored raw,
//     flagged in its size word, as mksquashfs does.
//   - Superblock flags: NO_XATTRS (no xattr table, offset all ones), no export
//     table (offset all ones, EXPORTABLE clear), DUPLICATES (identical files
//     share data) and ALWAYS_FRAGMENTS (file tails are packed into fragments).
//   - Table order follows mksquashfs: data and fragments, inode table,
//     directory table, fragment entries and index, id entries and index. The
//     kernel requires each index to follow its metadata block directly and the
//     directory table to end before the fragment entries.
//   - Inode mode fields hold only the permission, setuid, setgid and sticky
//     bits (mksquashfs SQUASHFS_MODE). Current kernels refuse an inode whose
//     stored mode carries file type bits; the type comes from the inode type.
//   - bytes_used excludes the zero padding to a 4 KiB multiple.
const (
	// BlockSize is the data block size of written images.
	BlockSize = 128 << 10
	blockLog  = 17

	flagAlwaysFragments = 0x0020
	flagDuplicates      = 0x0040
	flagNoXattrs        = 0x0200
	invalidTable        = ^uint64(0)
	devBlockPad         = 4096

	// maxWriteData bounds the file bytes in a Tree; block offsets in basic
	// file inodes are 32-bit.
	maxWriteData = 256 << 20
)

// ErrTree reports an invalid Tree operation.
var ErrTree = errors.New("squashfs: invalid tree operation")

// Tree is an in-memory directory tree written as a SquashFS image by Write.
// It is not safe for concurrent use.
type Tree struct {
	root  *node
	count int // nodes including the root
	bytes int64
}

type node struct {
	mode   fs.FileMode // fs.ModeDir, fs.ModeSymlink or regular, plus permission bits
	mtime  uint32
	data   []byte
	target string
	kids   map[string]*node
}

// NewTree returns a tree holding only its root directory.
func NewTree(perm fs.FileMode, mtime uint32) *Tree {
	return &Tree{root: &node{mode: fs.ModeDir | permOnly(perm), mtime: mtime, kids: map[string]*node{}}, count: 1}
}

func permOnly(m fs.FileMode) fs.FileMode {
	return m & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= maxNameLen && !strings.ContainsAny(name, "/\x00")
}

// split returns the parent directory and final name of a slash-separated
// relative path. "" and "." name the root (parent nil).
func (t *Tree) split(p string) (*node, string, error) {
	if p == "" || p == "." {
		return nil, "", nil
	}
	parts := strings.Split(p, "/")
	if len(parts) > maxDepth {
		return nil, "", fmt.Errorf("%w: %q is deeper than %d", ErrTree, p, maxDepth)
	}
	dir := t.root
	for i, part := range parts {
		if !validName(part) {
			return nil, "", fmt.Errorf("%w: bad path %q", ErrTree, p)
		}
		if i == len(parts)-1 {
			return dir, part, nil
		}
		next, ok := dir.kids[part]
		if !ok || !next.mode.IsDir() {
			return nil, "", fmt.Errorf("%w: %q: %s is not a directory", ErrTree, p, part)
		}
		dir = next
	}
	return dir, "", nil // unreachable
}

func (t *Tree) lookup(p string) (*node, error) {
	dir, name, err := t.split(p)
	if err != nil {
		return nil, err
	}
	if dir == nil {
		return t.root, nil
	}
	n, ok := dir.kids[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q does not exist", ErrTree, p)
	}
	return n, nil
}

// put adds or replaces a non-directory entry. Like cp and ln -sf, it
// replaces a file or symlink but refuses to replace a directory.
func (t *Tree) put(p string, n *node) error {
	dir, name, err := t.split(p)
	if err != nil {
		return err
	}
	if dir == nil {
		return fmt.Errorf("%w: cannot replace the root", ErrTree)
	}
	old, exists := dir.kids[name]
	if exists && old.mode.IsDir() {
		return fmt.Errorf("%w: %q is a directory", ErrTree, p)
	}
	delta := int64(len(n.data))
	if exists {
		delta -= int64(len(old.data))
	} else if t.count >= maxEntries {
		return fmt.Errorf("%w: more than %d entries", ErrBound, maxEntries)
	}
	if t.bytes+delta > maxWriteData {
		return fmt.Errorf("%w: more than %d file bytes", ErrBound, maxWriteData)
	}
	if !exists {
		t.count++
	}
	t.bytes += delta
	dir.kids[name] = n
	return nil
}

// Mkdir creates a directory whose parent exists. It fails if p exists.
func (t *Tree) Mkdir(p string, perm fs.FileMode, mtime uint32) error {
	dir, name, err := t.split(p)
	if err != nil {
		return err
	}
	if dir == nil {
		return fmt.Errorf("%w: the root exists", ErrTree)
	}
	if _, exists := dir.kids[name]; exists {
		return fmt.Errorf("%w: %q exists", ErrTree, p)
	}
	if t.count >= maxEntries {
		return fmt.Errorf("%w: more than %d entries", ErrBound, maxEntries)
	}
	t.count++
	dir.kids[name] = &node{mode: fs.ModeDir | permOnly(perm), mtime: mtime, kids: map[string]*node{}}
	return nil
}

// WriteFile creates or replaces a regular file. data is retained, not copied.
func (t *Tree) WriteFile(p string, data []byte, perm fs.FileMode, mtime uint32) error {
	return t.put(p, &node{mode: permOnly(perm), mtime: mtime, data: data})
}

// Symlink creates or replaces p as a symbolic link to target (mode 0777).
func (t *Tree) Symlink(target, p string, mtime uint32) error {
	if target == "" || len(target) > maxSymlinkLen || strings.IndexByte(target, 0) >= 0 {
		return fmt.Errorf("%w: bad symlink target for %q", ErrTree, p)
	}
	return t.put(p, &node{mode: fs.ModeSymlink | 0o777, mtime: mtime, target: target})
}

// Chmod sets the permission, setuid, setgid and sticky bits of p.
func (t *Tree) Chmod(p string, perm fs.FileMode) error {
	n, err := t.lookup(p)
	if err != nil {
		return err
	}
	if n.mode&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %q is a symlink", ErrTree, p)
	}
	n.mode = n.mode&fs.ModeType | permOnly(perm)
	return nil
}

// Stat describes p: Mode, ModTime, Size and Target are set; ownership is
// chosen when writing.
func (t *Tree) Stat(p string) (Entry, error) {
	n, err := t.lookup(p)
	if err != nil {
		return Entry{}, err
	}
	if p == "" {
		p = "."
	}
	return Entry{Path: p, Mode: n.mode, ModTime: n.mtime, Size: int64(len(n.data)), Target: n.target}, nil
}

// ReadFile returns the content of the regular file at p (not a copy).
func (t *Tree) ReadFile(p string) ([]byte, error) {
	n, err := t.lookup(p)
	if err != nil {
		return nil, err
	}
	if !n.mode.IsRegular() {
		return nil, fmt.Errorf("%w: %q is not a regular file", ErrTree, p)
	}
	return n.data, nil
}

// WriteOptions sets what Write stores besides the tree.
type WriteOptions struct {
	// UID and GID own every inode (mksquashfs -force-uid/-force-gid).
	UID, GID uint32
	// ModTime is the superblock creation time.
	ModTime uint32
}

// Write encodes the tree as a SquashFS 4.0 image with xz compression and
// BlockSize blocks, zero-padded to a 4 KiB multiple. The output is
// deterministic for a given tree and options.
func (t *Tree) Write(opts WriteOptions) ([]byte, error) {
	w := &imageWriter{opts: opts, state: map[*node]*nodeState{}}
	return w.write(t)
}

type nodeState struct {
	ino   uint32
	ref   uint64 // inode table block << 16 | offset
	files fileLayout
}

type fileLayout struct {
	start   uint64
	sizes   []uint32
	fragIdx uint32
	fragOff uint32
}

type imageWriter struct {
	opts  WriteOptions
	state map[*node]*nodeState
	order []*node // post-order, which is also inode number order
}

func sortedNames(n *node) []string {
	names := make([]string, 0, len(n.kids))
	for name := range n.kids {
		names = append(names, name)
	}
	sort.Strings(names) // byte order, as mksquashfs and the kernel expect
	return names
}

// number assigns inode numbers in post-order: children before their parent,
// the root last, the order in which inodes are written.
func (w *imageWriter) number(n *node, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("%w: tree deeper than %d", ErrBound, maxDepth)
	}
	if n.mode.IsDir() {
		for _, name := range sortedNames(n) {
			if err := w.number(n.kids[name], depth+1); err != nil {
				return err
			}
		}
	}
	w.order = append(w.order, n)
	w.state[n] = &nodeState{ino: uint32(len(w.order))}
	return nil
}

// dataBlock is a data or fragment block to compress.
type dataBlock struct {
	raw    []byte
	out    []byte
	stored bool
}

func (w *imageWriter) write(t *Tree) ([]byte, error) {
	if err := w.number(t.root, 1); err != nil {
		return nil, err
	}

	// Plan data: full blocks per unique file, tails packed into fragments.
	type plan struct {
		blocks []int // indexes into data
		frag   int   // fragment number or -1
		off    int
	}
	var data, frags []*dataBlock
	var fragBuf []byte
	plans := map[*node]*plan{}
	dedup := map[[32]byte]*plan{}
	flushFrag := func() {
		if len(fragBuf) > 0 {
			frags = append(frags, &dataBlock{raw: fragBuf})
			fragBuf = nil
		}
	}
	for _, n := range w.order {
		if !n.mode.IsRegular() {
			continue
		}
		sum := sha256.Sum256(n.data)
		if p, ok := dedup[sum]; ok {
			plans[n] = p
			continue
		}
		p := &plan{frag: -1}
		full := len(n.data) / BlockSize
		for i := 0; i < full; i++ {
			p.blocks = append(p.blocks, len(data))
			data = append(data, &dataBlock{raw: n.data[i*BlockSize : (i+1)*BlockSize]})
		}
		if tail := n.data[full*BlockSize:]; len(tail) > 0 {
			if len(fragBuf)+len(tail) > BlockSize {
				flushFrag()
			}
			p.frag, p.off = len(frags), len(fragBuf)
			fragBuf = append(fragBuf, tail...)
		}
		plans[n], dedup[sum] = p, p
	}
	flushFrag()
	if len(frags) > maxFragments {
		return nil, fmt.Errorf("%w: %d fragments", ErrBound, len(frags))
	}
	if err := compressAll(append(append([]*dataBlock{}, data...), frags...)); err != nil {
		return nil, err
	}

	out := make([]byte, superblockSize, superblockSize+int(t.bytes/2))
	sizeWord := func(b *dataBlock) uint32 {
		if b.stored {
			return uint32(len(b.out)) | dataStoredFlag
		}
		return uint32(len(b.out))
	}
	dataPos := make([]uint64, len(data))
	for i, b := range data {
		dataPos[i] = uint64(len(out))
		out = append(out, b.out...)
	}
	fragEntries := make([]byte, 0, 16*len(frags))
	for _, b := range frags {
		fragEntries = binary.LittleEndian.AppendUint64(fragEntries, uint64(len(out)))
		fragEntries = binary.LittleEndian.AppendUint32(fragEntries, sizeWord(b))
		fragEntries = binary.LittleEndian.AppendUint32(fragEntries, 0)
		out = append(out, b.out...)
	}
	for n, p := range plans {
		l := fileLayout{start: uint64(len(out)), fragIdx: noFragment}
		if len(p.blocks) > 0 {
			l.start = dataPos[p.blocks[0]]
		}
		for _, i := range p.blocks {
			l.sizes = append(l.sizes, sizeWord(data[i]))
		}
		if p.frag >= 0 {
			l.fragIdx, l.fragOff = uint32(p.frag), uint32(p.off)
		}
		w.state[n].files = l
	}
	if uint64(len(out)) > 1<<32-1 {
		return nil, fmt.Errorf("%w: data area beyond 4 GiB", ErrBound)
	}

	// Inode and directory tables.
	ids := []uint32{w.opts.UID}
	gidIdx := uint16(0)
	if w.opts.GID != w.opts.UID {
		ids, gidIdx = append(ids, w.opts.GID), 1
	}
	var inodes, dirs metaWriter
	rootIno := w.state[t.root].ino
	var emit func(n *node, parent uint32) error
	emit = func(n *node, parent uint32) error {
		st := w.state[n]
		var names []string
		if n.mode.IsDir() {
			names = sortedNames(n)
			for _, name := range names {
				if err := emit(n.kids[name], st.ino); err != nil {
					return err
				}
			}
		}
		hdr := func(typ uint16) []byte {
			b := make([]byte, 16, 64)
			le := binary.LittleEndian
			le.PutUint16(b[0:], typ)
			le.PutUint16(b[2:], unixMode(n.mode))
			le.PutUint16(b[4:], 0)
			le.PutUint16(b[6:], gidIdx)
			le.PutUint32(b[8:], n.mtime)
			le.PutUint32(b[12:], st.ino)
			return b
		}
		le := binary.LittleEndian
		var ino []byte
		switch {
		case n.mode.IsDir():
			listing, err := w.listing(n, names)
			if err != nil {
				return err
			}
			dirBlock, dirOff := dirs.pos()
			if err := dirs.write(listing); err != nil {
				return err
			}
			subdirs := uint32(0)
			for _, k := range n.kids {
				if k.mode.IsDir() {
					subdirs++
				}
			}
			size := uint32(len(listing)) + 3
			if size <= 0xffff {
				ino = hdr(inodeDir)
				ino = le.AppendUint32(ino, uint32(dirBlock))
				ino = le.AppendUint32(ino, 2+subdirs)
				ino = le.AppendUint16(ino, uint16(size))
				ino = le.AppendUint16(ino, dirOff)
				ino = le.AppendUint32(ino, parent)
			} else {
				ino = hdr(inodeExtDir)
				ino = le.AppendUint32(ino, 2+subdirs)
				ino = le.AppendUint32(ino, size)
				ino = le.AppendUint32(ino, uint32(dirBlock))
				ino = le.AppendUint32(ino, parent)
				ino = le.AppendUint16(ino, 0) // no directory index
				ino = le.AppendUint16(ino, dirOff)
				ino = le.AppendUint32(ino, noXattr)
			}
		case n.mode&fs.ModeSymlink != 0:
			ino = hdr(inodeSymlink)
			ino = le.AppendUint32(ino, 1)
			ino = le.AppendUint32(ino, uint32(len(n.target)))
			ino = append(ino, n.target...)
		default:
			l := st.files
			ino = hdr(inodeFile)
			ino = le.AppendUint32(ino, uint32(l.start))
			ino = le.AppendUint32(ino, l.fragIdx)
			ino = le.AppendUint32(ino, l.fragOff)
			ino = le.AppendUint32(ino, uint32(len(n.data)))
			for _, s := range l.sizes {
				ino = le.AppendUint32(ino, s)
			}
		}
		inoBlock, inoOff := inodes.pos()
		st.ref = inoBlock<<16 | uint64(inoOff)
		return inodes.write(ino)
	}
	if err := emit(t.root, rootIno+1); err != nil {
		return nil, err
	}
	if err := inodes.finish(); err != nil {
		return nil, err
	}
	if err := dirs.finish(); err != nil {
		return nil, err
	}
	inodeStart := uint64(len(out))
	out = append(out, inodes.out...)
	dirStart := uint64(len(out))
	out = append(out, dirs.out...)

	fragStart, err := appendIndexedTable(&out, fragEntries)
	if err != nil {
		return nil, err
	}
	idRaw := make([]byte, 0, 4*len(ids))
	for _, id := range ids {
		idRaw = binary.LittleEndian.AppendUint32(idRaw, id)
	}
	idStart, err := appendIndexedTable(&out, idRaw)
	if err != nil {
		return nil, err
	}

	used := uint64(len(out))
	sb := out[:superblockSize]
	le := binary.LittleEndian
	le.PutUint32(sb[0:], magic)
	le.PutUint32(sb[4:], uint32(len(w.order)))
	le.PutUint32(sb[8:], w.opts.ModTime)
	le.PutUint32(sb[12:], BlockSize)
	le.PutUint32(sb[16:], uint32(len(frags)))
	le.PutUint16(sb[20:], compressionXZ)
	le.PutUint16(sb[22:], blockLog)
	le.PutUint16(sb[24:], flagNoXattrs|flagDuplicates|flagAlwaysFragments)
	le.PutUint16(sb[26:], uint16(len(ids)))
	le.PutUint16(sb[28:], 4)
	le.PutUint16(sb[30:], 0)
	le.PutUint64(sb[32:], w.state[t.root].ref)
	le.PutUint64(sb[40:], used)
	le.PutUint64(sb[48:], idStart)
	le.PutUint64(sb[56:], invalidTable) // no xattrs
	le.PutUint64(sb[64:], inodeStart)
	le.PutUint64(sb[72:], dirStart)
	le.PutUint64(sb[80:], fragStart)
	le.PutUint64(sb[88:], invalidTable) // no export table
	if pad := len(out) % devBlockPad; pad != 0 {
		out = append(out, make([]byte, devBlockPad-pad)...)
	}
	return out, nil
}

// listing encodes a directory's entries: runs of at most 256 entries whose
// inodes start in the same metadata block, each with a header naming that
// block and a base inode number.
func (w *imageWriter) listing(n *node, names []string) ([]byte, error) {
	le := binary.LittleEndian
	var b []byte
	for i := 0; i < len(names); {
		first := w.state[n.kids[names[i]]]
		runBlock, base := first.ref>>16, first.ino
		j := i
		for j < len(names) && j-i < maxDirRun {
			st := w.state[n.kids[names[j]]]
			if d := int64(st.ino) - int64(base); st.ref>>16 != runBlock || d < -32768 || d > 32767 {
				break
			}
			j++
		}
		b = le.AppendUint32(b, uint32(j-i-1))
		b = le.AppendUint32(b, uint32(runBlock))
		b = le.AppendUint32(b, base)
		for k := i; k < j; k++ {
			kid := n.kids[names[k]]
			st := w.state[kid]
			typ := uint16(inodeFile)
			switch {
			case kid.mode.IsDir():
				typ = inodeDir
			case kid.mode&fs.ModeSymlink != 0:
				typ = inodeSymlink
			}
			b = le.AppendUint16(b, uint16(st.ref&0xffff))
			b = le.AppendUint16(b, uint16(int16(int64(st.ino)-int64(base))))
			b = le.AppendUint16(b, typ)
			b = le.AppendUint16(b, uint16(len(names[k])-1))
			b = append(b, names[k]...)
		}
		i = j
	}
	if uint64(len(b))+3 > 1<<32-1 {
		return nil, fmt.Errorf("%w: directory listing too large", ErrBound)
	}
	return b, nil
}

// appendIndexedTable writes raw as metadata blocks followed by the index of
// their absolute offsets, and returns the index offset.
func appendIndexedTable(out *[]byte, raw []byte) (uint64, error) {
	var m metaWriter
	if err := m.write(raw); err != nil {
		return 0, err
	}
	if err := m.finish(); err != nil {
		return 0, err
	}
	base := uint64(len(*out))
	*out = append(*out, m.out...)
	start := uint64(len(*out))
	for _, off := range m.starts {
		*out = binary.LittleEndian.AppendUint64(*out, base+off)
	}
	return start, nil
}

// metaWriter splits a byte stream into 8 KiB metadata blocks, each stored
// with a 16-bit header (bit 15: uncompressed).
type metaWriter struct {
	out    []byte
	cur    []byte
	starts []uint64 // offset of each block in out
}

// pos is where the next byte goes: the offset of its block in out and the
// offset inside that block's uncompressed data.
func (m *metaWriter) pos() (uint64, uint16) { return uint64(len(m.out)), uint16(len(m.cur)) }

func (m *metaWriter) write(b []byte) error {
	m.cur = append(m.cur, b...)
	for len(m.cur) >= metaBlockMax {
		if err := m.flush(m.cur[:metaBlockMax]); err != nil {
			return err
		}
		m.cur = append([]byte(nil), m.cur[metaBlockMax:]...)
	}
	return nil
}

func (m *metaWriter) finish() error {
	if len(m.cur) == 0 {
		return nil
	}
	err := m.flush(m.cur)
	m.cur = nil
	return err
}

func (m *metaWriter) flush(raw []byte) error {
	c, err := xzCompress(raw)
	if err != nil {
		return err
	}
	m.starts = append(m.starts, uint64(len(m.out)))
	if len(c) >= len(raw) {
		m.out = binary.LittleEndian.AppendUint16(m.out, uint16(len(raw))|metaStoredFlag)
		m.out = append(m.out, raw...)
		return nil
	}
	m.out = binary.LittleEndian.AppendUint16(m.out, uint16(len(c)))
	m.out = append(m.out, c...)
	return nil
}

// compressAll compresses blocks in parallel; the output does not depend on
// scheduling.
func compressAll(blocks []*dataBlock) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	sem := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	for _, b := range blocks {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			c, err := xzCompress(b.raw)
			if err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
				return
			}
			if len(c) >= len(b.raw) {
				b.out, b.stored = b.raw, true
			} else {
				b.out = c
			}
		}()
	}
	wg.Wait()
	return first
}

// xzCompress encodes raw as one kernel-compatible xz stream: LZMA2 only,
// CRC32 check, 128 KiB dictionary (see the package comment above).
func xzCompress(raw []byte) ([]byte, error) {
	var buf bytes.Buffer
	cfg := xz.WriterConfig{DictCap: BlockSize, CheckSum: xz.CRC32}
	zw, err := cfg.NewWriter(&buf)
	if err != nil {
		return nil, fmt.Errorf("squashfs: xz writer: %w", err)
	}
	if _, err := zw.Write(raw); err != nil {
		return nil, fmt.Errorf("squashfs: xz compress: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("squashfs: xz compress: %w", err)
	}
	return buf.Bytes(), nil
}
