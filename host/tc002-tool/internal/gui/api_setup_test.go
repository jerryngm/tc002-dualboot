package gui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
	"github.com/awtrix-weather/tc002-tool/internal/setupflow"
)

type offlineSetupResolver struct{}

func (offlineSetupResolver) Awtrix(context.Context, string) (packages.Artifact, error) {
	return packages.Artifact{Tag: "v1.3.0", Repo: packages.AwtrixRepo, AssetName: "usb-awtrix-ng-tc002.zip", Size: 100, SHA256: strings.Repeat("a", 64)}, nil
}
func (offlineSetupResolver) Pinned(_ context.Context, p packages.Pinned) (packages.Artifact, error) {
	return packages.PinnedArtifact(p), nil
}

func TestOldSetupVolumeRequiresCurrentImage(t *testing.T) {
	_, err := setupOnVolume(context.Background(), newSession(), runlog.New(runlog.Options{}), setupRequest{Volume: t.TempDir()}, setupflow.Deps{VerifyVolume: installer.DetectProvisioningSupport})
	if !errors.Is(err, installer.ErrUnsupportedMedia) || !strings.Contains(err.Error(), "Write the current USB image") {
		t.Fatal(err)
	}
}

func TestCancelEachSetupQuestion(t *testing.T) {
	const password = "fixture-network-secret"
	// Follow the longest branch, then start again and cancel one prompt later.
	for stop := 0; stop < 15; stop++ {
		final := false
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			root := t.TempDir()
			boot := filepath.Join(root, "tc002boot")
			if err := os.Mkdir(boot, 0700); err != nil {
				t.Fatal(err)
			}
			fixture := "schema=1\nread=ok\nuid=ccc4b277a6e3\nversion=V1.0.17\nfirmware=unbundled\n"
			if err := os.WriteFile(filepath.Join(boot, "mcu.status"), []byte(fixture), 0600); err != nil {
				t.Fatal(err)
			}
			s := newSession()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.ctx = ctx
			rec := runlog.New(runlog.Options{})
			deps := setupflow.Deps{VerifyVolume: func(string) error { return nil }, Resolver: offlineSetupResolver{}, HomeDir: func() (string, error) { return root, nil }, HostTimezone: func() string { return "UTC" }}
			done := make(chan error, 1)
			go func() { _, err := setupOnVolume(ctx, s, rec, setupRequest{Volume: root}, deps); done <- err }()
			for i := 0; ; i++ {
				var p *prompt
				for p == nil {
					s.mu.Lock()
					p = s.pending
					changed := s.changed
					s.mu.Unlock()
					if p != nil {
						break
					}
					select {
					case <-changed:
					case err := <-done:
						t.Fatalf("before question %d: %v", i, err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				if i == stop {
					final = p.Kind == "confirm"
					cancel()
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
					break
				}
				var answer string
				switch q := p.Question.(type) {
				case installer.Question:
					answer = q.Default
					switch q.ID {
					case installer.QuestionUSBApps:
						answer = "both"
					case installer.QuestionWifi, installer.QuestionMCUUpdate, installer.QuestionMCUConfirm:
						answer = "yes"
					case installer.QuestionSSHKey:
						answer = q.Options[0].Value
					}
				case installer.TextQuestion:
					if q.Secret {
						answer = password
					} else if q.ID == installer.QuestionWifi {
						answer = "home"
					} else {
						answer = "UTC"
					}
				default:
					t.Fatalf("unexpected prompt %v", p.Kind)
				}
				if !s.answer(p.ID, answer, false) {
					t.Fatal("answer refused")
				}
			}
			entries, err := os.ReadDir(boot)
			if err != nil || len(entries) != 1 || entries[0].Name() != "mcu.status" {
				t.Fatalf("drive changed: %v %v", entries, err)
			}
			path := filepath.Join(t.TempDir(), "debug.jsonl")
			if err := rec.SaveAs(path); err != nil {
				t.Fatal(err)
			}
			log, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(s.events)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(log), password) || strings.Contains(string(wire), password) {
				t.Fatal("Wi-Fi password appeared in output")
			}
		})
		if final {
			return
		}
	}
	t.Fatal("write confirmation was never reached")
}
