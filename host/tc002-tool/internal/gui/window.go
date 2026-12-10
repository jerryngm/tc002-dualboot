package gui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func browsers() []string {
	switch runtime.GOOS {
	case "darwin":
		var paths []string
		home, _ := os.UserHomeDir()
		for _, base := range []string{"/Applications", filepath.Join(home, "Applications")} {
			for _, name := range []string{"Google Chrome", "Microsoft Edge", "Chromium"} {
				paths = append(paths, filepath.Join(base, name+".app", "Contents", "MacOS", name))
			}
		}
		return paths
	case "windows":
		var paths []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
			if root := os.Getenv(env); root != "" {
				for _, path := range []string{"Google/Chrome/Application/chrome.exe", "Microsoft/Edge/Application/msedge.exe", "Chromium/Application/chrome.exe"} {
					paths = append(paths, filepath.Join(root, filepath.FromSlash(path)))
				}
			}
		}
		return paths
	default:
		return []string{"google-chrome", "google-chrome-stable", "microsoft-edge", "chromium", "chromium-browser"}
	}
}

// Window represents a launched browser window.
// Done is closed when an owned browser process exits; it is nil when the
// system default browser was opened via a launcher command.
type Window struct {
	Close func()
	Done  <-chan struct{}
}

// OpenWindow starts an isolated app window, or opens the default browser.
// Its cleanup waits for the owned process before removing its profile.
func OpenWindow(url string) (*Window, error) {
	for _, browser := range browsers() {
		path, err := exec.LookPath(browser)
		if err != nil {
			continue
		}
		dir, err := os.MkdirTemp("", "tc002-browser-*")
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(path, "--app="+url, "--user-data-dir="+dir, "--no-first-run", "--no-default-browser-check")
		if err = cmd.Start(); err != nil {
			os.RemoveAll(dir)
			continue
		}
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		return &Window{
			Done: done,
			Close: func() {
				select {
				case <-done:
				default:
					if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
						cmd.Process.Kill()
						<-done
					} else {
						select {
						case <-done:
						case <-time.After(2 * time.Second):
							cmd.Process.Kill()
							<-done
						}
					}
				}
				os.RemoveAll(dir)
			},
		}, nil
	}
	var cmd *exec.Cmd
	ctx, cancel := context.WithCancel(context.Background())
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", url)
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("open browser: %w", err)
	}
	go cmd.Wait()
	return &Window{Close: cancel}, nil
}
