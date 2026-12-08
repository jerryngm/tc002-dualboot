package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

func volumeCandidates(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, "findmnt", "--json", "--list", "--output", "TARGET,LABEL").Output()
	if err != nil {
		return nil, fmt.Errorf("list mounted drives: %w", err)
	}
	return parseFindmnt(out)
}
func parseFindmnt(out []byte) ([]string, error) {
	var mounts struct {
		Filesystems []struct{ Target, Label string }
	}
	if err := json.Unmarshal(out, &mounts); err != nil {
		return nil, err
	}
	var paths []string
	for _, m := range mounts.Filesystems {
		if m.Label == "TC002BOOT" && (strings.HasPrefix(m.Target, "/media/") || strings.HasPrefix(m.Target, "/run/media/") || strings.HasPrefix(m.Target, "/mnt/")) {
			paths = append(paths, m.Target)
		}
	}
	return paths, nil
}
