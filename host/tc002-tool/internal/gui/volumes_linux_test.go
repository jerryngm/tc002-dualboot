package gui

import (
	"slices"
	"testing"
)

func TestFindmntVolumeCandidates(t *testing.T) {
	paths, err := parseFindmnt([]byte(`{"filesystems":[{"target":"/media/me/drive one","label":"TC002BOOT"},{"target":"/run/media/me/clock","label":"TC002BOOT"},{"target":"/","label":"TC002BOOT"},{"target":"/media/me/wrong","label":"OTHER"}]}`))
	if err != nil || !slices.Equal(paths, []string{"/media/me/drive one", "/run/media/me/clock"}) {
		t.Fatalf("unexpected mounts %v: %v", paths, err)
	}
	if _, err := parseFindmnt([]byte("broken")); err == nil {
		t.Fatal("expected parse error")
	}
}
