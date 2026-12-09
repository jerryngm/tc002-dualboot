package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tc002-tool/internal/installer"
	"tc002-tool/internal/installer/installertest"
)

func resFixture(t *testing.T, name string, full bool) []byte {
	t.Helper()
	img, err := os.ReadFile(filepath.Join("..", "installer", "testdata", "res-"+name+".sqsh"))
	if err != nil {
		t.Fatal(err)
	}
	if full {
		img = append(img, bytes.Repeat([]byte{0xFF}, installer.ResSize-len(img))...)
	}
	return img
}

// stageRes inspects img as want and returns its digest.
func stageRes(t *testing.T, img []byte, want installer.ResKind) string {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"image": img, "want": want})
	result, err := inspectRes(context.Background(), nil, args)
	if err != nil {
		t.Fatalf("inspect %s: %v", want, err)
	}
	return result.(resView).SHA256
}

func resMock(t *testing.T) (*installertest.MockTransport, *int) {
	mock := installertest.NewMockTransport()
	mock.ProcMTD = "dev:    size   erasesize  name\nmtd3: 00800000 00010000 \"res\"\n"
	return mock, useMock(t, mock)
}

func TestOfflineResInspection(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		ok         bool
	}{
		{"stock", "stock", true}, {"atomic", "atomicstack", true}, {"other", "stock", false}, {"stock", "atomicstack", false}, {"stock", "anything", false},
	} {
		t.Run(tc.name+"-"+tc.want, func(t *testing.T) {
			img := resFixture(t, tc.name, false)
			args, _ := json.Marshal(map[string]any{"image": img, "want": tc.want})
			result, err := inspectRes(context.Background(), nil, args)
			if (err == nil) != tc.ok {
				t.Fatalf("result %v error %v", result, err)
			}
			if tc.ok {
				raw, _ := json.Marshal(result)
				if !strings.Contains(string(raw), installer.ResDigest(img)) || !strings.Contains(string(raw), `"full":false`) {
					t.Fatalf("missing digest in %s", raw)
				}
			}
		})
	}
}

func TestResInstallAndRestoreWriteTheCheckedImages(t *testing.T) {
	stockImg, atomicImg := resFixture(t, "stock", true), resFixture(t, "atomic", true)
	stock := stageRes(t, stockImg, installer.ResStock)
	atomic := stageRes(t, atomicImg, installer.ResAtomicstack)

	mock, _ := resMock(t)
	out := runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "install", "experimental": true, "imageSha256": atomic, "stockSha256": stock}, approve, nil)
	if out.err != nil {
		t.Fatalf("install: %v (%s)", out.err.Data, out.err.Detail)
	}
	if len(out.confirms) != 1 || out.confirms[0].Kind != installer.ConfirmResWrite || out.confirms[0].Copy == nil || out.confirms[0].Copy.Mode != modeTypeWord {
		t.Fatalf("confirmations %+v", out.confirms)
	}
	if raw, _ := json.Marshal(out.result); !strings.Contains(string(raw), `"kind":"atomicstack"`) || !mock.Rebooted {
		t.Fatalf("install result %s rebooted=%v", raw, mock.Rebooted)
	}

	mock, _ = resMock(t)
	out = runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "restore", "stockSha256": stock}, approve, nil)
	if out.err != nil || !mock.Rebooted {
		t.Fatalf("restore: %+v rebooted=%v", out.err, mock.Rebooted)
	}
	if raw, _ := json.Marshal(out.result); !strings.Contains(string(raw), `"kind":"stock"`) {
		t.Fatalf("restore result %s", raw)
	}
}

func TestResWrongKindRefused(t *testing.T) {
	// The check refuses a file of the other kind before it can be staged.
	args, _ := json.Marshal(map[string]any{"image": resFixture(t, "atomic", true), "want": "stock"})
	if _, err := inspectRes(context.Background(), nil, args); err == nil {
		t.Fatal("Atomicstack image accepted as the stock backup")
	}
	// A stock backup that is not a whole-partition dump cannot be the way back.
	short := stageRes(t, resFixture(t, "stock", false), installer.ResStock)
	atomic := stageRes(t, resFixture(t, "atomic", false), installer.ResAtomicstack)
	mock, dials := resMock(t)
	out := runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "install", "experimental": true, "imageSha256": atomic, "stockSha256": short}, approve, nil)
	if out.err == nil || out.err.Code != "res_image" || *dials != 0 || len(mock.Commands) != 0 {
		t.Fatalf("partial stock backup accepted: %+v", out.err)
	}
	// Install without the experimental acknowledgement or with a stale digest.
	stock := stageRes(t, resFixture(t, "stock", true), installer.ResStock)
	for _, args := range []map[string]any{
		{"addr": "192.168.1.50", "mode": "install", "imageSha256": atomic, "stockSha256": stock},
		{"addr": "192.168.1.50", "mode": "install", "experimental": true, "imageSha256": stock, "stockSha256": stock},
		{"addr": "192.168.1.50", "mode": "restore", "stockSha256": atomic},
	} {
		if out := runOperation(t, "res.write", args, approve, nil); out.err == nil || *dials != 0 {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestResDeclinedConfirmWritesNothing(t *testing.T) {
	stock := stageRes(t, resFixture(t, "stock", true), installer.ResStock)
	atomic := stageRes(t, resFixture(t, "atomic", true), installer.ResAtomicstack)
	mock, dials := resMock(t)
	out := runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "install", "experimental": true, "imageSha256": atomic, "stockSha256": stock},
		func(installer.ConfirmKind) string { return "" }, nil)
	if out.err == nil || out.err.Code != "declined" {
		t.Fatalf("expected a declined error, got %+v", out.err)
	}
	if *dials != 0 || len(mock.Commands) != 0 || mock.Wrote() {
		t.Fatalf("clock contacted after declining: %v", mock.Commands)
	}
}

func TestResWriteOutcomesMapToCodes(t *testing.T) {
	stock := stageRes(t, resFixture(t, "stock", true), installer.ResStock)
	for result, code := range map[string]string{
		"rolled_back":       "res_unchanged",
		"not_written":       "res_unchanged",
		"failed_unrestored": codeResRestoreNeeded,
		"none":              "res_unknown",
	} {
		mock, _ := resMock(t)
		mock.ResResult = result
		out := runOperation(t, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "restore", "stockSha256": stock}, approve, nil)
		if out.err == nil || out.err.Code != code {
			t.Fatalf("%s: got %+v, want code %s", result, out.err, code)
		}
	}
}

func TestResWriteCriticalOnlyUntilDetached(t *testing.T) {
	stock := stageRes(t, resFixture(t, "stock", true), installer.ResStock)
	mock, _ := resMock(t)
	mock.ResDropDials = 2
	s := newSession()
	var mu sync.Mutex
	seen := map[string]bool{}
	previous := configureInstaller
	configureInstaller = func(cfg *installer.Config) {
		previous(cfg)
		next := cfg.OnProgress
		cfg.OnProgress = func(e installer.ProgressEvent) {
			next(e)
			active, _, _ := s.criticalState()
			mu.Lock()
			seen[e.Step+":"+string(e.Level)] = active
			mu.Unlock()
		}
	}
	t.Cleanup(func() { configureInstaller = previous })
	out := runOperationOn(t, s, "res.write", map[string]any{"addr": "192.168.1.50", "mode": "restore", "stockSha256": stock}, approve, nil)
	if out.err != nil {
		t.Fatalf("restore: %s", out.err.Detail)
	}
	// Launching the writer cannot be cancelled; waiting for the clock can.
	mu.Lock()
	defer mu.Unlock()
	for step, want := range map[string]bool{"res:warning": true, "res-wait:warning": false, "res-wait:info": false, "res-verify:info": false} {
		if got, ok := seen[step]; !ok || got != want {
			t.Errorf("%s: seen %v critical %v, want %v", step, ok, got, want)
		}
	}
}
