package packages

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func pinnedRelease(p Pinned, digest string, size int64) githubRelease {
	return githubRelease{TagName: p.Tag, Assets: []githubAsset{
		{ID: 9, Name: p.AssetName, Size: size, Digest: "sha256:" + digest, DownloadURL: PinnedArtifact(p).URL},
		{ID: 10, Name: p.AssetName + ".sha256", Size: 90, Digest: "sha256:" + strings.Repeat("b", 64), DownloadURL: PinnedArtifact(p).URL + ".sha256"},
	}}
}

func tagURL(p Pinned) string { return githubAPI + p.Repo + "/releases/tags/" + p.Tag }

func TestResolvePinned(t *testing.T) {
	for _, p := range []Pinned{NshboxPinned, AtomicstackPinned} {
		t.Run(p.Name, func(t *testing.T) {
			d := fakeDoer{responses: map[string]string{tagURL(p): releaseJSON(t, pinnedRelease(p, p.SHA256, p.Size))}}
			art, err := ResolvePinned(context.Background(), d, p)
			if err != nil {
				t.Fatalf("ResolvePinned: %v", err)
			}
			want := PinnedArtifact(p)
			want.AssetID = 9
			if art != want {
				t.Fatalf("got %+v, want %+v", art, want)
			}
		})
	}
}

func TestResolvePinnedRejectsRepublishedAsset(t *testing.T) {
	p := NshboxPinned
	d := fakeDoer{responses: map[string]string{tagURL(p): releaseJSON(t, pinnedRelease(p, strings.Repeat("c", 64), p.Size))}}
	if _, err := ResolvePinned(context.Background(), d, p); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}

func TestResolvePinnedRejectsMissingAsset(t *testing.T) {
	p := NshboxPinned
	d := fakeDoer{responses: map[string]string{tagURL(p): releaseJSON(t, githubRelease{TagName: p.Tag})}}
	if _, err := ResolvePinned(context.Background(), d, p); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("want ErrUnsupportedFormat, got %v", err)
	}
}

func TestResolvePinnedRejectsTagMismatch(t *testing.T) {
	p := NshboxPinned
	rel := pinnedRelease(p, p.SHA256, p.Size)
	rel.TagName = "v0.9.2"
	d := fakeDoer{responses: map[string]string{tagURL(p): releaseJSON(t, rel)}}
	if _, err := ResolvePinned(context.Background(), d, p); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("want tag mismatch, got %v", err)
	}
}

func TestFetchPinnedVerifiesDigest(t *testing.T) {
	data := "nshbox-bytes"
	art := Artifact{AssetName: "nshbox", URL: "https://github.com/x/y/releases/download/v1/nshbox", Size: int64(len(data)), SHA256: sha256Hex([]byte(data))}
	d := fakeDoer{responses: map[string]string{art.URL: data}}
	got, err := Fetch(context.Background(), d, art)
	if err != nil || string(got) != data {
		t.Fatalf("Fetch: %q %v", got, err)
	}
	d.responses[art.URL] = "nshbox-bytez"
	if _, err := Fetch(context.Background(), d, art); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}
