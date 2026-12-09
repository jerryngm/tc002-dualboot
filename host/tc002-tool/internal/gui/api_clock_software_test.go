package gui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"testing"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
	"tc002-tool/internal/installer/packages"
)

type staticDoer struct{ body []byte }

func (d staticDoer) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(d.body))}, nil
}

// useToolboxRelease serves a synthetic reviewed nshbox offline and returns it.
func useToolboxRelease(t *testing.T) []byte {
	t.Helper()
	bin := []byte("\x7fELF-synthetic-nshbox")
	sum := sha256.Sum256(bin)
	pin := packages.NshboxPinned
	pin.Size, pin.SHA256 = int64(len(bin)), hex.EncodeToString(sum[:])
	previous := toolboxOptions
	toolboxOptions = func() installer.ToolboxOptions {
		return installer.ToolboxOptions{Pin: pin, Resolver: offlineSetupResolver{}, Client: staticDoer{bin}}
	}
	t.Cleanup(func() { toolboxOptions = previous })
	return bin
}

func TestToolboxDeclinedNeverContactsClock(t *testing.T) {
	mock := installertest.NewMockTransport()
	dials := useMock(t, mock)
	useToolboxRelease(t)
	for _, action := range []string{"device.toolboxInstall", "device.toolboxRemove"} {
		out := runOperation(t, action, map[string]any{"addr": "192.168.1.50"}, func(installer.ConfirmKind) string { return "" }, nil)
		if out.err == nil || out.err.Code != "declined" {
			t.Fatalf("%s: %+v", action, out.err)
		}
		if len(out.confirms) != 1 || out.confirms[0].Copy == nil || out.confirms[0].Copy.Level != levelWarning {
			t.Fatalf("%s: confirms %+v", action, out.confirms)
		}
	}
	if *dials != 0 || mock.Wrote() {
		t.Fatalf("declined consent reached the clock: %d dials, %v", *dials, mock.Commands)
	}
}

func TestToolboxInstallStatusRemoveThroughSession(t *testing.T) {
	mock := installertest.NewMockTransport()
	useMock(t, mock)
	bin := useToolboxRelease(t)
	s := newSession()
	out := runOperationOn(t, s, "device.toolboxInstall", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err != nil {
		t.Fatalf("install: %v (%s)", out.err.Data, out.err.Detail)
	}
	res := out.result.(*installer.ToolboxResult)
	if !res.Changed || !res.State.Installed || !bytes.Equal(mock.Pushed[installertest.ToolboxPath], bin) {
		t.Fatalf("result %+v", res)
	}
	if len(out.confirms) != 1 || out.confirms[0].Kind != ConfirmToolboxInstall {
		t.Fatalf("confirms %+v", out.confirms)
	}
	if active, since, _ := s.criticalState(); active || since.IsZero() {
		t.Fatalf("the write must run as a critical step and end it (active=%v since=%v)", active, since)
	}

	out = runOperation(t, "device.toolboxStatus", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err != nil || !out.result.(*installer.ToolboxState).Installed || len(out.confirms) != 0 {
		t.Fatalf("status: %+v", out)
	}

	out = runOperation(t, "device.toolboxRemove", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err != nil || !out.result.(*installer.ToolboxResult).Changed || mock.Pushed[installertest.ToolboxPath] != nil {
		t.Fatalf("remove: %+v", out)
	}
}

func TestToolboxRemoveExplainsForeignLink(t *testing.T) {
	mock := installertest.NewMockTransport()
	mock.Links[installertest.ToolboxPath] = true
	useMock(t, mock)
	useToolboxRelease(t)
	out := runOperation(t, "device.toolboxRemove", map[string]any{"addr": "192.168.1.50"}, approve, nil)
	if out.err == nil || out.err.Code != "toolbox_not_ours" || mock.Wrote() {
		t.Fatalf("%+v", out.err)
	}
}

func TestToolboxRejectsBadAddressBeforeConsent(t *testing.T) {
	useMock(t, installertest.NewMockTransport())
	out := runOperation(t, "device.toolboxInstall", map[string]any{"addr": "not an address"}, approve, nil)
	if out.err == nil || out.err.Code != "bad_address" || len(out.confirms) != 0 {
		t.Fatalf("%+v", out)
	}
}
