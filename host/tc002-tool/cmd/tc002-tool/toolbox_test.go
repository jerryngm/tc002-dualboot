package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
	"tc002-tool/internal/installer/packages"
)

// staticDoer serves body for every request.
type staticDoer struct{ body []byte }

func (d staticDoer) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(d.body))}, nil
}

// withToolboxMock routes the toolbox command to mock with a synthetic
// reviewed nshbox, answers confirmations with answer and counts connections.
func withToolboxMock(t *testing.T, mock *installertest.MockTransport, answer bool) (bin []byte, dials *int, asked *int) {
	t.Helper()
	bin = []byte("\x7fELF-synthetic-nshbox")
	sum := sha256.Sum256(bin)
	pin := packages.NshboxPinned
	pin.Size, pin.SHA256 = int64(len(bin)), hex.EncodeToString(sum[:])
	dials, asked = new(int), new(int)
	oldO, oldC, oldI := toolboxOptions, toolboxConfirm, toolboxInstaller
	toolboxOptions = func() installer.ToolboxOptions {
		return installer.ToolboxOptions{Pin: pin, Resolver: offlineResolver{}, Client: staticDoer{bin}}
	}
	toolboxConfirm = func(installer.ConfirmRequest) (bool, error) { *asked++; return answer, nil }
	toolboxInstaller = func(addr string) *installer.Installer {
		return installer.New(installer.Config{Addr: addr, LoadAssets: installertest.FakeAssets,
			Dial: func(context.Context, string) (installer.Transport, error) { *dials++; return mock, nil }})
	}
	t.Cleanup(func() { toolboxOptions, toolboxConfirm, toolboxInstaller = oldO, oldC, oldI })
	return bin, dials, asked
}

func runToolboxTest(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := runToolbox(context.Background(), args, &out, &errb)
	return rc, out.String(), errb.String()
}

func TestToolboxDeclinedNeverConnects(t *testing.T) {
	mock := installertest.NewMockTransport()
	_, dials, asked := withToolboxMock(t, mock, false)
	for _, op := range []string{"install", "remove"} {
		rc, _, errs := runToolboxTest(op, "--host", "192.168.1.50")
		if rc != 1 || !strings.Contains(errs, "Nothing was changed") {
			t.Fatalf("%s: rc=%d stderr=%s", op, rc, errs)
		}
	}
	if *asked != 2 || *dials != 0 {
		t.Fatalf("asked %d, dialled %d", *asked, *dials)
	}
}

func TestToolboxInstallStatusRemove(t *testing.T) {
	mock := installertest.NewMockTransport()
	bin, _, asked := withToolboxMock(t, mock, false)
	rc, out, errs := runToolboxTest("install", "--host", "192.168.1.50", "--yes")
	if rc != 0 || !strings.Contains(out, "installed at /data/bin/nshbox") || !bytes.Equal(mock.Pushed[installertest.ToolboxPath], bin) {
		t.Fatalf("install: rc=%d out=%s err=%s", rc, out, errs)
	}
	rc, out, errs = runToolboxTest("status", "--json", "192.168.1.50")
	var st installer.ToolboxState
	if rc != 0 || json.Unmarshal([]byte(out), &st) != nil || !st.Installed || st.Path != installer.StockToolboxPath {
		t.Fatalf("status: rc=%d out=%s err=%s", rc, out, errs)
	}
	rc, out, errs = runToolboxTest("remove", "--host", "192.168.1.50", "--yes")
	if rc != 0 || !strings.Contains(out, "removed") || mock.Pushed[installertest.ToolboxPath] != nil {
		t.Fatalf("remove: rc=%d out=%s err=%s", rc, out, errs)
	}
	if *asked != 0 {
		t.Fatal("--yes must skip the prompt; status never asks")
	}
}

func TestToolboxRemoveLeavesLinkAlone(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.Links[installertest.ToolboxPath] = true
	withToolboxMock(t, mock, true)
	rc, _, errs := runToolboxTest("remove", "--host", "192.168.1.50")
	if rc != 1 || !strings.Contains(errs, "link") || mock.Wrote() {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
}

func TestToolboxUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"install"}, {"status", "--host", "1.2.3.4", "extra", "more"}} {
		if rc, _, _ := runToolboxTest(args...); rc != 2 {
			t.Errorf("%v: rc=%d", args, rc)
		}
	}
}
