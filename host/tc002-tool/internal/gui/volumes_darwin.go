package gui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

func volumeCandidates(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir("/Volumes")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() && (e.Name() == "TC002BOOT" || strings.HasPrefix(e.Name(), "TC002BOOT ")) {
			paths = append(paths, filepath.Join("/Volumes", e.Name()))
		}
	}
	return paths, ctx.Err()
}
