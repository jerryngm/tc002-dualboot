package installer

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // verifying the format's SHA-1 trailer
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkRecord(t *testing.T, rec []byte, ssid string, flags, pskLen byte, psk []byte) {
	t.Helper()
	want := append([]byte("AWNGWIFI"), 1, flags, byte(len(ssid)), pskLen, 0, 0, 0, 0)
	want = append(want, ssid...)
	want = append(want, psk...)
	sum := sha1.Sum(want) //nolint:gosec
	want = append(want, sum[:]...)
	if !bytes.Equal(rec, want) {
		t.Fatalf("record\n got %x\nwant %x", rec, want)
	}
}

func TestEncodeAwtrixWifi(t *testing.T) {
	// IEEE 802.11i test vector.
	psk, _ := hex.DecodeString("f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e")
	rec, err := EncodeAwtrixWifi("IEEE", []byte("password"))
	if err != nil {
		t.Fatal(err)
	}
	checkRecord(t, rec, "IEEE", 0, 32, psk)
	if len(rec) != 16+4+32+20 {
		t.Fatalf("len %d", len(rec))
	}

	open, err := EncodeAwtrixWifi("Cafe", nil)
	if err != nil {
		t.Fatal(err)
	}
	checkRecord(t, open, "Cafe", 1, 0, nil)

	hexKey := strings.Repeat("ab", 32)
	raw, err := EncodeAwtrixWifi("Net", []byte(hexKey))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := hex.DecodeString(hexKey)
	checkRecord(t, raw, "Net", 0, 32, key)
}

func TestEncodeAwtrixWifiRejectsInvalid(t *testing.T) {
	for name, c := range map[string]struct{ ssid, pw string }{
		"empty ssid":     {"", "password"},
		"long ssid":      {strings.Repeat("x", 33), "password"},
		"short password": {"n", "1234567"},
		"long password":  {"n", strings.Repeat("a", 65)},
		"control char":   {"n", "pass\nword1"},
		"del char":       {"n", "pass\x7fword1"},
		"64 non-hex":     {"n", strings.Repeat("g", 64)},
	} {
		_, err := EncodeAwtrixWifi(c.ssid, []byte(c.pw))
		if !errors.Is(err, errWifiInvalid) {
			t.Errorf("%s: err = %v", name, err)
		} else if strings.Contains(err.Error(), c.pw) {
			t.Errorf("%s: error leaks the password", name)
		}
	}
}

func wifiSelection() Selection {
	return Selection{USBApps: []USBAppChoice{USBAppAwtrix}, InternalApp: InternalAppStock, Toolbox: ToolboxNeither,
		WifiSSID: "HomeNet", WifiReplace: true, WifiPassword: NewSecret([]byte("correct horse battery"))}
}

func TestStageWritesWifiRecordWithoutLeakingPassword(t *testing.T) {
	f := newFixture(t)
	old := wifiReviewedTag
	wifiReviewedTag = fixtureTag // the synthetic release stands in for the reviewed one
	t.Cleanup(func() { wifiReviewedTag = old })
	root := supportedMedia(t)
	if err := f.stager(root, wifiSelection()).Stage(context.Background()); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	prov := filepath.Join(root, "tc002boot", "provision")
	rawReq, err := os.ReadFile(filepath.Join(prov, "request.txt"))
	if err != nil {
		t.Fatal(err)
	}
	kv := map[string]string{}
	for _, l := range strings.Split(strings.TrimSuffix(string(rawReq), "\n"), "\n") {
		k, v, _ := strings.Cut(l, "=")
		kv[k] = v
	}
	want, err := EncodeAwtrixWifi("HomeNet", []byte("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	if kv["wifi"] != "set" || kv["wifi_replace"] != "1" || kv["wifi_file"] != "pkg/"+kv["id"]+".wifi" ||
		kv["wifi_sha256"] != shaHex(want) || kv["wifi_size"] != fmt.Sprint(len(want)) {
		t.Fatalf("request = %v", kv)
	}
	path := filepath.Join(prov, filepath.FromSlash(kv["wifi_file"]))
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("wifi file mismatch: %v", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("wifi file mode %v", info.Mode())
	}
	// The passphrase must appear nowhere on the volume; the SSID only in the record.
	err = filepath.Walk(root, func(p string, info os.FileInfo, werr error) error {
		if werr != nil || info.IsDir() {
			return werr
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if bytes.Contains(b, []byte("correct horse")) {
			t.Errorf("password found in %s", p)
		}
		if p != path && bytes.Contains(b, []byte("HomeNet")) {
			t.Errorf("SSID found in %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStageRefusesWifiForOtherAppOrTag(t *testing.T) {
	f := newFixture(t) // tag v9.9.9 is not the reviewed tag
	root := supportedMedia(t)
	before := snapshot(t, root)
	if err := f.stager(root, wifiSelection()).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("other tag: %v", err)
	}
	stock := wifiSelection()
	stock.USBApps, stock.USBDefault = nil, USBDefaultStock
	stock.Toolbox = ToolboxUSB
	if err := f.stager(root, stock).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("no USB app: %v", err)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used: %v", f.doer.calls)
	}
	if after := snapshot(t, root); after != before {
		t.Fatalf("volume changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestSecretNeverFormats(t *testing.T) {
	s := NewSecret([]byte("hunter2hunter2"))
	if out := fmt.Sprintf("%v %+v %#v %s %q", s, s, s, s, s); strings.Contains(out, "hunter2") {
		t.Fatal(out)
	}
}

func TestStageWifiForAtomicstackOnlySkipsReviewedTagCheck(t *testing.T) {
	f := newFixture(t) // the AWTRIX tag is not the reviewed one, but AWTRIX is not selected
	root := supportedMedia(t)
	sel := wifiSelection()
	sel.USBApps, sel.USBDefault = []USBAppChoice{USBAppAtomic}, ""
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	_, kv := readRequest(t, root)
	if kv["apps"] != "atomicstack" || kv["wifi"] != "set" || kv["wifi_file"] != "pkg/"+kv["id"]+".wifi" {
		t.Fatalf("request = %v", kv)
	}
	// With AWTRIX also selected the reviewed tag applies again.
	root2 := supportedMedia(t)
	sel.USBApps = []USBAppChoice{USBAppAwtrix, USBAppAtomic}
	if err := f.stager(root2, sel).Stage(context.Background()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("both apps with an unreviewed AWTRIX tag: %v", err)
	}
}
