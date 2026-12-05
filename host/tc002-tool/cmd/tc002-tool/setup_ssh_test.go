package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"golang.org/x/crypto/ssh"
)

// writeKeyPair writes id_ed25519 and id_ed25519.pub under dir/.ssh and
// returns the public line and the private key path.
func writeKeyPair(t *testing.T, dir string) (string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spk, _ := ssh.NewPublicKey(pub)
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(dir, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(spk))) + " me@host"
	privPath := filepath.Join(sshDir, "id_ed25519")
	if err := os.WriteFile(privPath, pem.EncodeToMemory(blk), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privPath+".pub", []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return line, privPath
}

func TestSetupSSHKeyFlagDryRunJSON(t *testing.T) {
	withOffline(t, true) // a terminal must not make --ssh-key guided
	dir := t.TempDir()
	line, priv := writeKeyPair(t, dir)
	logPath := filepath.Join(dir, "run.jsonl")
	// Passing the private key path resolves to its .pub sibling.
	rc, out, errs := runSetupTest([]string{"--dry-run", "--json", "--toolbox", "neither", "--ssh-key", priv, "--debug-log", logPath}, "")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if !strings.Contains(errs, "Using the public key") {
		t.Fatalf("stderr=%s", errs)
	}
	var p installer.SetupPreview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	if p.Selection.SSHKey != line || p.SSHKey == nil || p.SSHKey.Type != "ssh-ed25519" || len(p.Packages) != 0 {
		t.Fatalf("preview %+v", p)
	}
	logRaw, _ := os.ReadFile(logPath)
	b64 := strings.Fields(line)[1]
	if strings.Contains(string(logRaw), b64) || strings.Contains(string(logRaw), "me@host") ||
		!strings.Contains(string(logRaw), `"choice":"ssh-ed25519"`) {
		t.Fatalf("log=%s", logRaw)
	}
}

func TestSetupSSHKeyFlagRejectsBadKeys(t *testing.T) {
	withOffline(t, false)
	dir := t.TempDir()
	_, priv := writeKeyPair(t, dir)
	lonely := filepath.Join(dir, "lonely")
	raw, _ := os.ReadFile(priv)
	if err := os.WriteFile(lonely, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--dry-run", "--ssh-key", lonely},
		{"--dry-run", "--ssh-key", filepath.Join(dir, "missing.pub")},
		{"--dry-run", "10.0.0.2", "--ssh-key", priv + ".pub"}, // flag after a positional
	} {
		rc, out, errs := runSetupTest(args, "")
		if rc != 2 {
			t.Fatalf("%v: rc=%d, want 2", args, rc)
		}
		if strings.Contains(out+errs, "PRIVATE KEY") || strings.Contains(out+errs, strings.Split(string(raw), "\n")[1]) {
			t.Fatalf("%v: output echoes the private key", args)
		}
	}
}

func TestSetupKeyOnlyStageAndNextSteps(t *testing.T) {
	withOffline(t, false)
	withVolumeCheck(t, func(string) error { return nil })
	dir := t.TempDir()
	line, priv := writeKeyPair(t, dir)
	vol := t.TempDir()
	// The volume lacks the provisioning marker, so staging is refused; this
	// still proves a key-only selection reaches the stager.
	rc, _, errs := runSetupTest([]string{"--usb-volume", vol, "--toolbox", "neither", "--ssh-key", priv + ".pub"}, "")
	if rc != 1 || !strings.Contains(errs, "tc002-usb-boot.img.xz") || strings.Contains(errs, "nothing to stage") {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	var b strings.Builder
	k, err := installer.LoadSSHPublicKey(priv + ".pub")
	if err != nil || k.Line != line {
		t.Fatal(err)
	}
	sum := k.Summary()
	printSSHNextSteps(&b, &sum, k.IdentityFile)
	s := b.String()
	for _, want := range []string{"power-cycle", "ssh -i " + priv + " root@<clock-ip>", "AWTRIX screen", "ssh=added", "result.txt"} {
		if !strings.Contains(s, want) {
			t.Fatalf("next steps lack %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, strings.Fields(line)[1]) {
		t.Fatal("next steps print the key")
	}
}

func TestSetupGuidedOffersDiscoveredKey(t *testing.T) {
	withOffline(t, true)
	home := t.TempDir()
	line, _ := writeKeyPair(t, home)
	setupHomeDir = func() (string, error) { return home, nil }
	// USB app default (stock), internal default, toolbox default (usb), SSH key default
	// (the discovered key), confirm default, then skip the debug log.
	rc, out, errs := runSetupTest([]string{"--dry-run"}, "\n\n\n\n\n\n")
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errs)
	}
	if !strings.Contains(errs, "SSH access to the USB system") || !strings.Contains(errs, "id_ed25519.pub (ED25519)") ||
		!strings.Contains(errs, "Don't add a key") {
		t.Fatalf("stderr=%s", errs)
	}
	if !strings.Contains(out, "SSH key: ssh-ed25519 SHA256:") || !strings.Contains(out, "authorized_keys") ||
		strings.Contains(out+errs, strings.Fields(line)[1]) {
		t.Fatalf("stdout=%s", out)
	}
}

func TestSetupGuidedWithoutKeysExplainsSSHKeygen(t *testing.T) {
	withOffline(t, true)
	rc, out, errs := runSetupTest([]string{"--dry-run"}, "\n\n\n\n\n\n")
	if rc != 0 || !strings.Contains(errs, "ssh-keygen -t ed25519") || strings.Contains(out, "SSH key:") {
		t.Fatalf("rc=%d stdout=%s stderr=%s", rc, out, errs)
	}
}
