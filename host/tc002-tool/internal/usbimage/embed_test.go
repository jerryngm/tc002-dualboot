package usbimage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tc002-tool/internal/usbimage/usbimagetest"
)

func TestEmbeddedPlaceholderFailsClosed(t *testing.T) {
	if _, err := Embedded(); !errors.Is(err, ErrPlaceholder) {
		t.Fatalf("Embedded() with the development placeholder = %v, want ErrPlaceholder", err)
	}
	if _, err := ParsePin("url=TC002_PLACEHOLDER\nsha256=TC002_PLACEHOLDER\n"); !errors.Is(err, ErrPlaceholder) {
		t.Fatalf("ParsePin() with placeholder values = %v, want ErrPlaceholder", err)
	}
	pin, err := Pinned()
	if err != nil {
		t.Fatalf("Pinned() with committed pinned.txt = %v", err)
	}
	if !strings.HasPrefix(pin.URL, "https://") || !strings.HasSuffix(pin.URL, "/"+ImageName) || !ValidDigest(pin.SHA256) {
		t.Fatalf("invalid committed pin: %+v", pin)
	}
}

func TestEmbeddedDigestChecks(t *testing.T) {
	img, _ := usbimagetest.Image(t, 1<<20, BootLabel)
	digest := Digest(img)
	sums := digest + "  " + ImageName + "\n"
	pinned := "url=https://example.invalid/releases/download/v1/" + ImageName + "\nsha256=" + digest + "\n"

	src, err := embedded(img, sums, pinned)
	if err != nil || !src.Pinned || src.SHA256 != digest {
		t.Fatalf("pinned image: %+v, %v", src, err)
	}
	other := strings.Repeat("a", 64)
	src, err = embedded(img, sums, strings.Replace(pinned, digest, other, 1))
	if err != nil || src.Pinned {
		t.Fatalf("unpinned image must load but report Pinned=false: %+v, %v", src, err)
	}
	if _, err := embedded(img, other+"  "+ImageName+"\n", pinned); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("tampered embedded image: %v", err)
	}
	if _, err := embedded(img, digest+"  other.img.xz\n", pinned); err == nil {
		t.Fatal("SHA256SUMS without the image entry must fail")
	}
	if _, err := embedded([]byte("TC002_PLACEHOLDER_USB_IMAGE"), sums, pinned); !errors.Is(err, ErrPlaceholder) {
		t.Fatalf("placeholder bytes: %v", err)
	}
}

func TestParsePin(t *testing.T) {
	good := "# comment\nurl=https://github.com/o/r/releases/download/v1/" + ImageName + "\nsha256=" + strings.Repeat("B", 64) + "\n"
	pin, err := ParsePin(good)
	if err != nil || pin.SHA256 != strings.Repeat("b", 64) {
		t.Fatalf("ParsePin: %+v, %v", pin, err)
	}
	for _, bad := range []string{
		"url=http://example.invalid/" + ImageName + "\nsha256=" + strings.Repeat("b", 64),
		"url=https://example.invalid/other.xz\nsha256=" + strings.Repeat("b", 64),
		"url=https://example.invalid/" + ImageName + "\nsha256=xyz",
		"bogus line",
	} {
		if _, err := ParsePin(bad); err == nil {
			t.Fatalf("ParsePin(%q) accepted", bad)
		}
	}
}

func TestInspectAcceptsTC002Image(t *testing.T) {
	img, raw := usbimagetest.Image(t, 2<<20, BootLabel)
	var seen int64
	info, err := Inspect(context.Background(), img, 4<<20, func(n int64) { seen = n })
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(raw)) || info.SHA256 != Digest(raw) || info.Label != BootLabel || seen != info.Size {
		t.Fatalf("unexpected info %+v (progress %d)", info, seen)
	}
}

func TestInspectRejectsOtherLabel(t *testing.T) {
	img, _ := usbimagetest.Image(t, 1<<20, "RASPIFIRM")
	if _, err := Inspect(context.Background(), img, 4<<20, nil); !errors.Is(err, ErrNotTC002Image) || !strings.Contains(err.Error(), "RASPIFIRM") {
		t.Fatalf("non-TC002BOOT image: %v", err)
	}
}

func TestInspectRejectsMissingMBR(t *testing.T) {
	raw := usbimagetest.Raw(1<<20, BootLabel)
	raw[510] = 0
	if _, err := Inspect(context.Background(), usbimagetest.Compress(t, raw), 4<<20, nil); !errors.Is(err, ErrNotTC002Image) {
		t.Fatalf("image without MBR: %v", err)
	}
	raw = usbimagetest.Raw(1<<20, BootLabel)
	raw[446+4] = 0xEE
	if _, err := Inspect(context.Background(), usbimagetest.Compress(t, raw), 4<<20, nil); !errors.Is(err, ErrNotTC002Image) {
		t.Fatalf("GPT protective MBR: %v", err)
	}
	if _, err := Inspect(context.Background(), raw, 4<<20, nil); !errors.Is(err, ErrNotTC002Image) {
		t.Fatalf("uncompressed input: %v", err)
	}
}

func TestInspectRejectsImageLargerThanLimit(t *testing.T) {
	img, _ := usbimagetest.Image(t, 2<<20, BootLabel)
	if _, err := Inspect(context.Background(), img, 1<<20, nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("image larger than the drive: %v", err)
	}
}

func TestInspectHonoursCancel(t *testing.T) {
	img, _ := usbimagetest.Image(t, 2<<20, BootLabel)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx, img, 4<<20, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled inspect: %v", err)
	}
}

func TestReadApprovedDetectsTamperingAfterApproval(t *testing.T) {
	img, _ := usbimagetest.Image(t, 1<<20, BootLabel)
	path := filepath.Join(t.TempDir(), "custom.img.xz")
	if err := os.WriteFile(path, img, 0o600); err != nil {
		t.Fatal(err)
	}
	approved := Digest(img)
	src, err := ReadApproved(path, approved)
	if err != nil || !src.Custom || src.SHA256 != approved {
		t.Fatalf("approved image: %+v, %v", src, err)
	}
	tampered := append([]byte(nil), img...)
	tampered[len(tampered)/2] ^= 0xFF
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadApproved(path, approved); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("tampered image: %v", err)
	}
	if _, err := ReadApproved(path, "not-a-digest"); err == nil {
		t.Fatal("invalid approved digest accepted")
	}
	if _, err := ReadApproved(t.TempDir(), approved); err == nil {
		t.Fatal("directory accepted as image")
	}
}
