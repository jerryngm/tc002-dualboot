package installer

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func ed25519Pair(t *testing.T) (ed25519.PrivateKey, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return priv, spk
}

func authLine(pk ssh.PublicKey, comment string) string {
	l := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk)))
	if comment != "" {
		l += " " + comment
	}
	return l
}

func rsaPublic(t *testing.T, bits int) ssh.PublicKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	spk, err := ssh.NewPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return spk
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func privatePEM(t *testing.T, priv ed25519.PrivateKey) string {
	t.Helper()
	blk, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(blk))
}

func TestParseSSHPublicKeyAcceptsAndCanonicalizes(t *testing.T) {
	_, pk := ed25519Pair(t)
	base := authLine(pk, "")
	k, err := ParseSSHPublicKey([]byte("  " + base + "   jerry@laptop \n"))
	if err != nil {
		t.Fatal(err)
	}
	if k.Line != base+" jerry@laptop" || k.Type != ssh.KeyAlgoED25519 || k.Fingerprint != ssh.FingerprintSHA256(pk) {
		t.Fatalf("key %+v", k)
	}
	// A comment with non-ASCII or control characters is dropped, not staged.
	for _, c := range []string{"café", "a\x01b"} {
		k, err := ParseSSHPublicKey([]byte(base + " " + c))
		if err != nil || k.Line != base || k.Comment != "" {
			t.Fatalf("comment %q: %+v %v", c, k, err)
		}
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecpk, _ := ssh.NewPublicKey(&ec.PublicKey)
	if k, err := ParseSSHPublicKey([]byte(authLine(ecpk, ""))); err != nil || k.Type != ssh.KeyAlgoECDSA256 {
		t.Fatalf("ecdsa: %+v %v", k, err)
	}
	if k, err := ParseSSHPublicKey([]byte(authLine(rsaPublic(t, 2048), "r"))); err != nil || k.Bits != 2048 || k.TypeLabel() != "RSA 2048" {
		t.Fatalf("rsa 2048: %+v %v", k, err)
	}
}

func TestParseSSHPublicKeyRefuses(t *testing.T) {
	priv, pk := ed25519Pair(t)
	line := authLine(pk, "c")
	cases := map[string]string{
		"rsa 1024":       authLine(rsaPublic(t, 1024), ""),
		"options prefix": `command="/bin/sh" ` + line,
		"from option":    `from="10.0.0.1" ` + line,
		"two lines":      line + "\n" + line,
		"empty":          "",
		"garbage":        "ssh-ed25519 not-base64!!",
		"private key":    privatePEM(t, priv),
	}
	for name, in := range cases {
		_, err := ParseSSHPublicKey([]byte(in))
		if !errors.Is(err, errSSHKey) {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if name == "private key" && strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("error echoes content: %v", err)
		}
	}
	if err := (Selection{SSHKey: cases["rsa 1024"]}).Normalize().Validate(); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("selection with RSA 1024: %v", err)
	}
	if err := (Selection{SSHKey: cases["options prefix"]}).Normalize().Validate(); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("selection with options: %v", err)
	}
}

func TestSelectionWithKeyIsValidForAnyApp(t *testing.T) {
	_, pk := ed25519Pair(t)
	for _, sel := range []Selection{
		{SSHKey: authLine(pk, "")},
		{USBApps: []USBAppChoice{USBAppAwtrix}, Toolbox: ToolboxUSB, SSHKey: authLine(pk, "x")},
		{USBApps: []USBAppChoice{USBAppAtomic}, Toolbox: ToolboxUSB, SSHKey: authLine(pk, "x")},
	} {
		if err := sel.Normalize().Validate(); err != nil {
			t.Fatalf("%+v: %v", sel, err)
		}
	}
}

func TestLoadSSHPublicKey(t *testing.T) {
	dir := t.TempDir()
	priv, pk := ed25519Pair(t)
	pem := privatePEM(t, priv)
	line := authLine(pk, "me@host")

	// Public key file next to its private key.
	writeFile(t, filepath.Join(dir, "id_ed25519"), pem)
	writeFile(t, filepath.Join(dir, "id_ed25519.pub"), line+"\n")
	k, err := LoadSSHPublicKey(filepath.Join(dir, "id_ed25519.pub"))
	if err != nil || k.Line != line || k.FromPrivate || k.IdentityFile != filepath.Join(dir, "id_ed25519") {
		t.Fatalf("pub: %+v %v", k, err)
	}

	// A private key path resolves to its .pub sibling.
	k, err = LoadSSHPublicKey(filepath.Join(dir, "id_ed25519"))
	if err != nil || !k.FromPrivate || k.Line != line || k.Path != filepath.Join(dir, "id_ed25519.pub") {
		t.Fatalf("private with sibling: %+v %v", k, err)
	}

	// A private key alone is refused without echoing it.
	writeFile(t, filepath.Join(dir, "lonely"), pem)
	_, err = LoadSSHPublicKey(filepath.Join(dir, "lonely"))
	if err == nil || !strings.Contains(err.Error(), "private key") || strings.Contains(err.Error(), "BEGIN") ||
		strings.Contains(err.Error(), strings.Split(pem, "\n")[1]) {
		t.Fatalf("lonely private key: %v", err)
	}

	// Oversized file is refused.
	writeFile(t, filepath.Join(dir, "big.pub"), strings.Repeat("a", maxSSHKeyRead+1))
	if _, err := LoadSSHPublicKey(filepath.Join(dir, "big.pub")); err == nil || !strings.Contains(err.Error(), "KiB") {
		t.Fatalf("big: %v", err)
	}

	// "~/" expands to the home directory.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFile(t, filepath.Join(home, ".ssh", "k.pub"), line)
	if k, err := LoadSSHPublicKey("~/.ssh/k.pub"); err != nil || k.Path != filepath.Join(home, ".ssh", "k.pub") {
		t.Fatalf("tilde: %+v %v", k, err)
	}
}

func TestFindSSHPublicKeysOrdersEd25519First(t *testing.T) {
	home := t.TempDir()
	ssh := filepath.Join(home, ".ssh")
	_, edA := ed25519Pair(t)
	_, edB := ed25519Pair(t)
	writeFile(t, filepath.Join(ssh, "a_rsa.pub"), authLine(rsaPublic(t, 2048), ""))
	writeFile(t, filepath.Join(ssh, "z_ed.pub"), authLine(edB, ""))
	writeFile(t, filepath.Join(ssh, "m_ed.pub"), authLine(edA, "laptop"))
	writeFile(t, filepath.Join(ssh, "weak.pub"), authLine(rsaPublic(t, 1024), ""))
	writeFile(t, filepath.Join(ssh, "junk.pub"), "not a key")
	keys, err := FindSSHPublicKeys(home)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, k := range keys {
		names = append(names, filepath.Base(k.Path))
	}
	if strings.Join(names, ",") != "m_ed.pub,z_ed.pub,a_rsa.pub" {
		t.Fatalf("order %v", names)
	}
	if keys[0].Comment != "laptop" || !strings.HasPrefix(keys[0].Fingerprint, "SHA256:") {
		t.Fatalf("first %+v", keys[0])
	}
	if none, err := FindSSHPublicKeys(t.TempDir()); err != nil || len(none) != 0 {
		t.Fatalf("empty home: %v %v", none, err)
	}
}

func TestPreviewShowsKeyFingerprintOnly(t *testing.T) {
	_, pk := ed25519Pair(t)
	line := authLine(pk, "me@host")
	sel := Selection{SSHKey: line}
	p, err := PreviewSetup(context.Background(), sel, newFake(), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Destinations) != 1 {
		t.Fatalf("destinations %+v", p.Destinations)
	}
	d := p.Destinations[0]
	if d.Target != "usb" || d.Path != "TC002DATA:/tc002/ssh/authorized_keys" ||
		d.What != "SSH key: ssh-ed25519 "+ssh.FingerprintSHA256(pk) {
		t.Fatalf("destination %+v", d)
	}
	if p.SSHKey == nil || p.SSHKey.Fingerprint != ssh.FingerprintSHA256(pk) {
		t.Fatalf("summary %+v", p.SSHKey)
	}
	b64 := strings.Fields(line)[1]
	if strings.Contains(d.What, b64) || strings.Contains(d.Note, b64) {
		t.Fatal("preview prints the key")
	}
	raw, _ := json.Marshal(p)
	if !strings.Contains(string(raw), `"sshKey"`) {
		t.Fatalf("json lacks sshKey: %s", raw)
	}
}

func TestStageKeyOnly(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	_, pk := ed25519Pair(t)
	line := authLine(pk, "me@host")
	sel := Selection{InternalApp: InternalAppStock, Toolbox: ToolboxNeither, SSHKey: line}
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.doer.calls) != 0 {
		t.Fatalf("network used for a key-only stage: %v", f.doer.calls)
	}
	prov := filepath.Join(root, "tc002boot", "provision")
	raw, err := os.ReadFile(filepath.Join(prov, "request.txt"))
	if err != nil {
		t.Fatal(err)
	}
	content := []byte(line + "\n")
	sum := shaHex(content)
	want := "apps=\ndefault_app=keep\ntoolbox=keep\nssh_key=add\nssh_key_file=pkg/" + sum + ".pub\nssh_key_sha256=" + sum +
		"\nssh_key_size=" + strconv.Itoa(len(content)) + "\n"
	if !strings.HasSuffix(string(raw), want) {
		t.Fatalf("request:\n%s\nwant suffix:\n%s", raw, want)
	}
	got, err := os.ReadFile(filepath.Join(prov, "pkg", sum+".pub"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("key file %q %v", got, err)
	}
}

func TestStageKeyWithToolbox(t *testing.T) {
	f := newFixture(t)
	root := supportedMedia(t)
	_, pk := ed25519Pair(t)
	sel := DefaultGuidedSelection()
	sel.SSHKey = authLine(pk, "")
	if err := f.stager(root, sel).Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "tc002boot", "provision", "request.txt"))
	if !strings.Contains(string(raw), "\ntoolbox=install\n") || !strings.Contains(string(raw), "\nssh_key=add\n") {
		t.Fatalf("request:\n%s", raw)
	}
}

func TestGuidedSSHKeyQuestion(t *testing.T) {
	home := t.TempDir()
	_, pk := ed25519Pair(t)
	writeFile(t, filepath.Join(home, ".ssh", "id_ed25519.pub"), authLine(pk, "me@host"))
	keys, err := FindSSHPublicKeys(home)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %v %v", keys, err)
	}
	opts := GuidedOptions{OfferSSHKey: true, SSHKeys: keys, PreselectSSHKey: true}

	// Accept the preselected key.
	p := &scripted{answers: []any{"none", "stock", "neither", "keep", keys[0].Path, "yes"}}
	sel, prev, err := RunGuidedWith(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now, opts)
	if err != nil {
		t.Fatal(err)
	}
	q := p.asked[4]
	if q.ID != QuestionSSHKey || q.Default != keys[0].Path || len(q.Options) != 2 ||
		q.Options[0].Label != "id_ed25519.pub (ED25519)" || !strings.HasPrefix(q.Options[0].Description, "SHA256:") ||
		q.Options[1].Value != "none" {
		t.Fatalf("question %+v", q)
	}
	if sel.SSHKey != keys[0].Line || prev.SSHKey == nil {
		t.Fatalf("sel %+v", sel)
	}

	// Decline.
	p = &scripted{answers: []any{"none", "stock", "usb", "keep", "none", "yes"}}
	if sel, _, err = RunGuidedWith(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now, opts); err != nil || sel.SSHKey != "" {
		t.Fatalf("decline: %+v %v", sel, err)
	}

	// No keys: only "Don't add a key", with ssh-keygen help.
	q = SSHKeyQuestion(nil, Selection{}, true)
	if len(q.Options) != 1 || q.Default != "none" || !strings.Contains(q.Help, "ssh-keygen -t ed25519") {
		t.Fatalf("no keys %+v", q)
	}

	// The plain RunGuided flow is unchanged and never asks.
	p = &scripted{answers: []any{"none", "stock", "neither", "keep", "yes"}}
	if _, _, err := RunGuided(context.Background(), p, DefaultGuidedSelection(), newFake(), time.Now); err != nil {
		t.Fatal(err)
	}
	for _, q := range p.asked {
		if q.ID == QuestionSSHKey {
			t.Fatal("RunGuided asked for an SSH key")
		}
	}
}

func TestDriveSSHKeyGenerateSaveAndReuse(t *testing.T) {
	root := t.TempDir()
	k, err := PrepareDriveSSHKey(root)
	if err != nil {
		t.Fatal(err)
	}
	if k.Reused() || !k.Public.ClockOnly || k.Public.Type != "ssh-ed25519" {
		t.Fatalf("new key %+v", k.Public)
	}
	if _, err := os.Stat(DriveKeyPath(root)); !os.IsNotExist(err) {
		t.Fatal("key written before Save")
	}
	if err := k.Save(); err != nil {
		t.Fatal(err)
	}
	priv, err := os.ReadFile(DriveKeyPath(root))
	if err != nil || !strings.HasPrefix(string(priv), "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Fatalf("private key file: %v", err)
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil || ssh.FingerprintSHA256(signer.PublicKey()) != k.Public.Fingerprint {
		t.Fatalf("private key does not match public: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tc002boot", "ssh", "README.txt")); err != nil {
		t.Fatal(err)
	}
	if k.Reused() {
		t.Fatal("a saved new key must not report reuse")
	}
	again, err := PrepareDriveSSHKey(root)
	if err != nil || !again.Reused() || again.Public.Line != k.Public.Line {
		t.Fatalf("reuse: %v %+v", err, again)
	}
	if err := again.Save(); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(DriveKeyPath(root)); string(after) != string(priv) {
		t.Fatal("existing key overwritten")
	}
	if err := os.Remove(DriveKeyPath(root) + ".pub"); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareDriveSSHKey(root); err == nil {
		t.Fatal("half a key pair must be refused")
	}
}

func TestSSHKeyQuestionNeverPreselectsClockOnlyKey(t *testing.T) {
	root := t.TempDir()
	k, err := PrepareDriveSSHKey(root)
	if err != nil {
		t.Fatal(err)
	}
	q := SSHKeyQuestion([]SSHPublicKey{k.Public}, Selection{}, true)
	if q.Default != sshKeyNone || !strings.Contains(q.Options[0].Description, "anyone holding the drive") {
		t.Fatalf("question %+v", q)
	}
}

func TestDriveSSHKeyRefusesMismatchedPair(t *testing.T) {
	root := t.TempDir()
	k, _ := PrepareDriveSSHKey(root)
	if err := k.Save(); err != nil {
		t.Fatal(err)
	}
	other, _ := PrepareDriveSSHKey(t.TempDir())
	if err := os.WriteFile(DriveKeyPath(root)+".pub", []byte(other.Public.Line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareDriveSSHKey(root); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched pair: %v", err)
	}
}
