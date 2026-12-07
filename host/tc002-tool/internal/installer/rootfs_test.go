package installer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRootfsRecoveryWritesControlFiles(t *testing.T) {
	for _, tc := range []struct {
		action RootfsAction
		files  map[string]string
		absent []string
	}{
		{RootfsReset, map[string]string{"tc002boot/rootfs.reset": "reset\n"}, []string{"tc002boot/rootfs.safe", "tc002boot/boot.once"}},
		{RootfsSafeBoot, map[string]string{"tc002boot/rootfs.safe": "safe\n", "tc002boot/boot.once": ""}, []string{"tc002boot/rootfs.reset"}},
		{RootfsResume, map[string]string{"tc002boot/rootfs.resume": "resume\n"}, []string{"tc002boot/rootfs.reset", "tc002boot/rootfs.safe", "tc002boot/boot.once"}},
	} {
		root := supportedMedia(t)
		paths, err := RootfsRecovery{VolumeRoot: root, Action: tc.action, VerifyVolume: okVolume}.Run()
		if err != nil {
			t.Fatalf("%s: %v", tc.action, err)
		}
		if len(paths) != len(tc.files) {
			t.Errorf("%s: paths = %v", tc.action, paths)
		}
		for p, want := range tc.files {
			got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
			if err != nil || string(got) != want {
				t.Errorf("%s: %s = %q, %v; want %q", tc.action, p, got, err, want)
			}
		}
		for _, p := range tc.absent {
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
				t.Errorf("%s: unexpected %s", tc.action, p)
			}
		}
	}
}

func TestRootfsRecoveryDryRunWritesNothing(t *testing.T) {
	root := supportedMedia(t)
	before := snapshot(t, root)
	paths, err := RootfsRecovery{VolumeRoot: root, Action: RootfsSafeBoot, DryRun: true, VerifyVolume: okVolume}.Run()
	if err != nil || len(paths) != 2 {
		t.Fatalf("paths = %v, err = %v", paths, err)
	}
	if snapshot(t, root) != before {
		t.Fatal("dry run changed the volume")
	}
}

func TestRootfsRecoveryRefusesOldMediaAndBadInput(t *testing.T) {
	old := makeMedia(t, cpioArchive(newcEntry("etc/tc002-provision", 0o100644,
		[]byte("tc002-provision/2\ntc002-provision/3\ntc002-provision/4\ntc002-provision/5\n"))), "")
	before := snapshot(t, old)
	if _, err := (RootfsRecovery{VolumeRoot: old, Action: RootfsReset, VerifyVolume: okVolume}).Run(); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("old media: %v", err)
	}
	if snapshot(t, old) != before {
		t.Fatal("old media changed")
	}
	root := supportedMedia(t)
	if _, err := (RootfsRecovery{VolumeRoot: root, Action: "wipe", VerifyVolume: okVolume}).Run(); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("bad action: %v", err)
	}
	bad := func(string) error { return errors.New("nope") }
	if _, err := (RootfsRecovery{VolumeRoot: root, Action: RootfsReset, VerifyVolume: bad}).Run(); !errors.Is(err, ErrBadVolume) {
		t.Fatalf("bad volume: %v", err)
	}
}
