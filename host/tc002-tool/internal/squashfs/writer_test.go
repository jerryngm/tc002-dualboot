package squashfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"strings"
	"testing"
)

type wantEntry struct {
	mode   fs.FileMode
	data   []byte
	target string
	mtime  uint32
}

func randomBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	r.Read(b)
	return b
}

// sampleTree covers every inode and layout case the writer produces.
func sampleTree(t *testing.T) (*Tree, map[string]wantEntry) {
	t.Helper()
	r := rand.New(rand.NewSource(1))
	want := map[string]wantEntry{".": {mode: fs.ModeDir | 0o755, mtime: 100}}
	tree := NewTree(0o755, 100)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := func(p string, perm fs.FileMode) {
		must(tree.Mkdir(p, perm, 200))
		want[p] = wantEntry{mode: fs.ModeDir | perm, mtime: 200}
	}
	file := func(p string, data []byte, perm fs.FileMode) {
		must(tree.WriteFile(p, data, perm, 300))
		want[p] = wantEntry{mode: perm, data: data, mtime: 300}
	}
	link := func(target, p string) {
		must(tree.Symlink(target, p, 400))
		want[p] = wantEntry{mode: fs.ModeSymlink | 0o777, target: target, mtime: 400}
	}
	dir("bin", 0o755)
	dir("etc", 0o770)
	dir("empty", 0o700)
	dir("etc/deep", 0o750)
	file("etc/empty", nil, 0o644)
	file("etc/cfg", []byte("startupLibPath = \"/res/lib/libzkgui.so\"\n"), 0o660)
	file("etc/deep/suid", []byte("x"), 0o755|fs.ModeSetuid|fs.ModeSticky)
	file("bin/busybox", randomBytes(r, 2*BlockSize+777), 0o755) // incompressible: stored blocks
	file("bin/exact", bytes.Repeat([]byte("abc"), BlockSize/3+1)[:BlockSize], 0o755)
	file("bin/text", []byte(strings.Repeat("hello squashfs\n", 30000)), 0o644)
	file("bin/dup", []byte(strings.Repeat("hello squashfs\n", 30000)), 0o600)
	file("bin/big-tail", randomBytes(r, BlockSize-10), 0o644) // forces a second fragment
	link("busybox", "bin/sh")
	link("../etc/cfg", "bin/cfg-link")
	link(strings.Repeat("t", maxSymlinkLen), "bin/long-link")
	// More than 256 entries with long names: several runs, several metadata
	// blocks, and a listing beyond 64 KiB that needs an extended inode.
	dir("many", 0o755)
	for i := 0; i < 320; i++ {
		name := fmt.Sprintf("many/%03d-%s", i, strings.Repeat("n", 200))
		if i%3 == 0 {
			link("x", name)
		} else {
			file(name, []byte(name), 0o644)
		}
	}
	return tree, want
}

func TestWriteRoundTrip(t *testing.T) {
	tree, want := sampleTree(t)
	img, err := tree.Write(WriteOptions{UID: 1000, GID: 1001, ModTime: 1234})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(img)%devBlockPad != 0 {
		t.Fatalf("image of %d bytes is not padded to %d", len(img), devBlockPad)
	}
	fsys, err := Open(img)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if fsys.ModTime() != 1234 {
		t.Fatalf("superblock time %d", fsys.ModTime())
	}
	seen := map[string]bool{}
	err = fsys.WalkAll(func(e Entry) error {
		w, ok := want[e.Path]
		if !ok {
			return fmt.Errorf("unexpected entry %s", e.Path)
		}
		seen[e.Path] = true
		if e.Mode != w.mode || e.Target != w.target || e.ModTime != w.mtime || e.UID != 1000 || e.GID != 1001 {
			return fmt.Errorf("%s: got mode %v target %q mtime %d owner %d:%d, want %v %q %d 1000:1001",
				e.Path, e.Mode, e.Target, e.ModTime, e.UID, e.GID, w.mode, w.target, w.mtime)
		}
		if e.Mode.IsRegular() {
			got, err := fsys.ReadFile(e.Path)
			if err != nil {
				return err
			}
			if !bytes.Equal(got, w.data) || e.Size != int64(len(w.data)) {
				return fmt.Errorf("%s: content differs", e.Path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != len(want) {
		t.Fatalf("walked %d entries, want %d", len(seen), len(want))
	}
	// The legacy walk still refuses symlinks, and ReadFile does not follow them.
	if err := fsys.Walk(func(string, fs.FileMode, int64) error { return nil }); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Walk = %v, want ErrUnsupported", err)
	}
	if _, err := fsys.ReadFile("bin/sh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReadFile(symlink) = %v, want ErrNotFound", err)
	}
	if _, err := fsys.ReadFile("bin/cfg-link/x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReadFile through a symlink = %v, want ErrNotFound", err)
	}
	again, err := tree.Write(WriteOptions{UID: 1000, GID: 1001, ModTime: 1234})
	if err != nil || !bytes.Equal(img, again) {
		t.Fatalf("Write is not deterministic (err %v)", err)
	}
}

func TestWriteSharesDuplicateData(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), BlockSize/5) // two blocks
	one, two := NewTree(0o755, 0), NewTree(0o755, 0)
	_ = one.WriteFile("a", data, 0o644, 0)
	_ = two.WriteFile("a", data, 0o644, 0)
	_ = two.WriteFile("b", data, 0o644, 0)
	a, err := one.Write(WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := two.Write(WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// One more inode and directory entry, not another copy of the data.
	if used := func(img []byte) uint64 { return binary.LittleEndian.Uint64(img[40:]) }; used(b)-used(a) > 64 {
		t.Fatalf("duplicate file grew the image by %d bytes", used(b)-used(a))
	}
}

func TestEmptyTree(t *testing.T) {
	img, err := NewTree(0o700, 5).Write(WriteOptions{UID: 7, GID: 7})
	if err != nil {
		t.Fatal(err)
	}
	fsys, err := Open(img)
	if err != nil {
		t.Fatal(err)
	}
	var got []Entry
	if err := fsys.WalkAll(func(e Entry) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Mode != fs.ModeDir|0o700 || got[0].UID != 7 || got[0].GID != 7 {
		t.Fatalf("entries %+v", got)
	}
}

func TestTreeOperations(t *testing.T) {
	tree := NewTree(0o755, 0)
	if err := tree.Mkdir("d", 0o755, 0); err != nil {
		t.Fatal(err)
	}
	if err := tree.WriteFile("d/f", []byte("1"), 0o644, 0); err != nil {
		t.Fatal(err)
	}
	if err := tree.Symlink("f", "d/f", 0); err != nil {
		t.Fatalf("a symlink replaces a file like ln -sf: %v", err)
	}
	if err := tree.WriteFile("d/f", []byte("2"), 0o600, 0); err != nil {
		t.Fatalf("a file replaces a symlink like cp: %v", err)
	}
	if err := tree.Chmod("", 0o750); err != nil {
		t.Fatal(err)
	}
	if st, _ := tree.Stat("."); st.Mode != fs.ModeDir|0o750 {
		t.Fatalf("root mode %v", st.Mode)
	}
	for name, err := range map[string]error{
		"file over dir":    tree.WriteFile("d", nil, 0o644, 0),
		"link over dir":    tree.Symlink("x", "d", 0),
		"missing parent":   tree.WriteFile("nope/f", nil, 0o644, 0),
		"file as parent":   tree.WriteFile("d/f/g", nil, 0o644, 0),
		"dot dot":          tree.WriteFile("d/../x", nil, 0o644, 0),
		"absolute":         tree.WriteFile("/x", nil, 0o644, 0),
		"empty component":  tree.WriteFile("d//x", nil, 0o644, 0),
		"long name":        tree.WriteFile(strings.Repeat("n", maxNameLen+1), nil, 0o644, 0),
		"empty target":     tree.Symlink("", "l", 0),
		"long target":      tree.Symlink(strings.Repeat("t", maxSymlinkLen+1), "l", 0),
		"mkdir existing":   tree.Mkdir("d", 0o755, 0),
		"chmod missing":    tree.Chmod("missing", 0o755),
		"replace the root": tree.WriteFile("", nil, 0o644, 0),
	} {
		if !errors.Is(err, ErrTree) {
			t.Errorf("%s: got %v, want ErrTree", name, err)
		}
	}
	if got, err := tree.ReadFile("d/f"); err != nil || string(got) != "2" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
}

func TestTreeEntryBound(t *testing.T) {
	tree := NewTree(0o755, 0)
	var err error
	for i := 0; err == nil && i <= maxEntries; i++ {
		err = tree.WriteFile(fmt.Sprintf("f%05d", i), nil, 0o644, 0)
	}
	if !errors.Is(err, ErrBound) {
		t.Fatalf("got %v, want ErrBound", err)
	}
}

// TestXZStreamsAreKernelCompatible parses the xz framing the writer emits:
// CRC32 check, one LZMA2 filter, dictionary no larger than BlockSize.
func TestXZStreamsAreKernelCompatible(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for _, raw := range [][]byte{[]byte("x"), bytes.Repeat([]byte{0}, BlockSize), randomBytes(r, BlockSize), []byte(strings.Repeat("abc", 3000))} {
		c, err := xzCompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkKernelXZ(c); err != nil {
			t.Fatalf("%d-byte input: %v", len(raw), err)
		}
		got, err := inflate(c, len(raw), true)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("round trip of %d bytes: %v", len(raw), err)
		}
	}
}

func checkKernelXZ(s []byte) error {
	if len(s) < 12+2 || !bytes.Equal(s[:6], []byte{0xFD, '7', 'z', 'X', 'Z', 0}) {
		return errors.New("no xz stream header")
	}
	if s[6] != 0 || s[7] != 0x01 {
		return fmt.Errorf("stream flags %#x %#x, want CRC32 (0x00 0x01)", s[6], s[7])
	}
	bh := s[12:]
	hdrSize := (int(bh[0]) + 1) * 4
	if len(bh) < hdrSize {
		return errors.New("truncated block header")
	}
	flags := bh[1]
	if nf := int(flags&0x03) + 1; nf != 1 {
		return fmt.Errorf("%d filters, want LZMA2 only", nf)
	}
	p := 2
	skipVarint := func() {
		for p < hdrSize && bh[p]&0x80 != 0 {
			p++
		}
		p++
	}
	if flags&0x40 != 0 {
		skipVarint()
	}
	if flags&0x80 != 0 {
		skipVarint()
	}
	if p+3 > hdrSize || bh[p] != 0x21 || bh[p+1] != 1 {
		return fmt.Errorf("filter %#x with %d property bytes, want LZMA2 (0x21) with 1", bh[p], bh[p+1])
	}
	code := bh[p+2]
	dict := uint64(2|code&1) << (code/2 + 11)
	if code > 40 || dict > BlockSize {
		return fmt.Errorf("LZMA2 dictionary %d bytes, want at most %d", dict, BlockSize)
	}
	return nil
}

func TestWalkAllReportsSymlinkFixture(t *testing.T) {
	fsys, err := Open(load(t, "symlink.sqsh"))
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]string{}
	err = fsys.WalkAll(func(e Entry) error {
		if e.UID != 0 || e.GID != 0 {
			return fmt.Errorf("%s owned by %d:%d, fixture is -all-root", e.Path, e.UID, e.GID)
		}
		if e.Mode&fs.ModeSymlink != 0 {
			links[e.Path] = e.Target
		}
		return nil
	})
	if err != nil || len(links) != 1 || links["x/link"] != "file" {
		t.Fatalf("links %v, err %v", links, err)
	}
}

// TestSymlinkInodeBounds feeds hand-made symlink inodes to the decoder.
func TestSymlinkInodeBounds(t *testing.T) {
	inode := func(typ uint16, size uint32, target string, xattr bool) []byte {
		b := make([]byte, 16)
		binary.LittleEndian.PutUint16(b, typ)
		b = binary.LittleEndian.AppendUint32(b, 1)
		b = binary.LittleEndian.AppendUint32(b, size)
		b = append(b, target...)
		if xattr {
			b = binary.LittleEndian.AppendUint32(b, 0)
		}
		return b
	}
	cases := map[string]struct {
		raw  []byte
		want error
	}{
		"ok":          {inode(inodeSymlink, 3, "abc", false), nil},
		"ext ok":      {append(inode(inodeExtSymlink, 3, "abc", false), 0xff, 0xff, 0xff, 0xff), nil},
		"ext xattr":   {inode(inodeExtSymlink, 3, "abc", true), ErrUnsupported},
		"empty":       {inode(inodeSymlink, 0, "", false), ErrBound},
		"too long":    {inode(inodeSymlink, maxSymlinkLen+1, strings.Repeat("a", maxSymlinkLen+1), false), ErrBound},
		"huge size":   {inode(inodeSymlink, 0xffffffff, "abc", false), ErrBound},
		"truncated":   {inode(inodeSymlink, 10, "abc", false), ErrCorrupt},
		"nul":         {inode(inodeSymlink, 3, "a\x00c", false), ErrCorrupt},
		"ext no room": {inode(inodeExtSymlink, 3, "abc", false), ErrCorrupt},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &FS{inodes: metaTable{buf: tc.raw, index: map[uint64]int{0: 0}}}
			in, err := f.loadInode(0)
			if tc.want == nil {
				if err != nil || in.kind != kindLink || in.target != "abc" {
					t.Fatalf("got %+v, %v", in, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// TestWrittenImageCorruptionNeverPanics flips bytes of a written image and
// reads it back; every failure must be an error.
func TestWrittenImageCorruptionNeverPanics(t *testing.T) {
	tree, _ := sampleTree(t)
	img, err := tree.Write(WriteOptions{UID: 1000, GID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	used := int(binary.LittleEndian.Uint64(img[40:]))
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 300; i++ {
		bad := append([]byte(nil), img...)
		// Bias towards the metadata at the end, where structure lives.
		pos := used - 1 - r.Intn(min(used, 16<<10))
		if i%4 == 0 {
			pos = r.Intn(superblockSize)
		}
		bad[pos] ^= byte(1 + r.Intn(255))
		fsys, err := Open(bad)
		if err != nil {
			continue
		}
		_ = fsys.WalkAll(func(e Entry) error {
			if e.Mode.IsRegular() {
				_, _ = fsys.ReadFile(e.Path)
			}
			return nil
		})
	}
}

// TestStoredModesHaveNoTypeBits reads the raw mode of every inode: like
// mksquashfs, the writer stores permission bits only, because current kernels
// refuse an inode whose stored mode carries S_IFMT bits.
func TestStoredModesHaveNoTypeBits(t *testing.T) {
	tree, _ := sampleTree(t)
	img, err := tree.Write(WriteOptions{UID: 1000, GID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Open(img)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	var visit func(ref uint64)
	visit = func(ref uint64) {
		pos, err := f.inodes.at(ref>>16, ref&0xffff)
		if err != nil {
			t.Fatal(err)
		}
		if mode := binary.LittleEndian.Uint16(f.inodes.buf[pos+2:]); mode&0o170000 != 0 {
			t.Fatalf("inode %#x stores mode %#o with file type bits", ref, mode)
		}
		checked++
		in, err := f.loadInode(ref)
		if err != nil {
			t.Fatal(err)
		}
		if in.kind != kindDir {
			return
		}
		entries, err := f.readDir(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			visit(e.ref)
		}
	}
	visit(f.rootRef)
	if checked < 300 {
		t.Fatalf("checked only %d inodes", checked)
	}
}
