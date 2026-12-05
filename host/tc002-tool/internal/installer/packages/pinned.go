package packages

import (
	"context"
	"fmt"
)

// Pinned is a reviewed third-party release. The plan uses reviewed compatible
// tags for these packages rather than "latest"; the published digest must
// match the reviewed one so a republished asset is refused.
type Pinned struct {
	Name      string
	Repo      string
	Tag       string
	AssetName string
	Size      int64
	SHA256    string
}

var (
	// NshboxPinned: standalone ARM32 nshbox from Daniel-Nashed/tc002-tools.
	NshboxPinned = Pinned{
		Name: "nshbox", Repo: "Daniel-Nashed/tc002-tools", Tag: "v0.9.1",
		AssetName: "nshbox-0.9.1-arm32", Size: 660704,
		SHA256: "445f5c390f224e45e43521c53d9ee6d162d72dc921c8fe099e8709e84f7da0c5",
	}
	// AtomicstackPinned: Atomicstack runtime tarball. Downloaded for the owner;
	// never redistributed while its terms remain unresolved.
	AtomicstackPinned = Pinned{
		Name: "atomicstack", Repo: "atomicstack/tc002-customisation", Tag: "v0.3.8",
		AssetName: "tc002-runtime-v0.3.8.tar.gz", Size: 3097361,
		SHA256: "1f1a7f3ec24d509d53fcb870ed39438112afe42134da3aeeafd27e160aab92ce",
	}
)

// ResolvePinned reads the reviewed tag's metadata and checks that the asset
// still has the reviewed size and digest. It does not download the asset.
func ResolvePinned(ctx context.Context, client Doer, p Pinned) (Artifact, error) {
	rel, err := fetchRelease(ctx, client, p.Repo, p.Tag)
	if err != nil {
		return Artifact{}, err
	}
	var found []githubAsset
	for _, a := range rel.Assets {
		if a.Name == p.AssetName {
			found = append(found, a)
		}
	}
	if len(found) != 1 {
		return Artifact{}, fmt.Errorf("%w: %s %s has %d assets named %s", ErrUnsupportedFormat, p.Repo, p.Tag, len(found), p.AssetName)
	}
	art, err := assetArtifact(p.Repo, rel, found[0], p.Size)
	if err != nil {
		return Artifact{}, err
	}
	if art.Size != p.Size || art.SHA256 != p.SHA256 {
		return Artifact{}, fmt.Errorf("%w: %s published %d bytes sha256 %s, reviewed %d bytes %s",
			ErrDigestMismatch, p.AssetName, art.Size, art.SHA256, p.Size, p.SHA256)
	}
	return art, nil
}

// PinnedArtifact returns the reviewed identity without contacting the network,
// for offline dry runs. URL follows the GitHub release download layout.
func PinnedArtifact(p Pinned) Artifact {
	return Artifact{
		Repo: p.Repo, Tag: p.Tag, AssetName: p.AssetName, Size: p.Size, SHA256: p.SHA256,
		URL: githubDownload + p.Repo + "/releases/download/" + p.Tag + "/" + p.AssetName,
	}
}

// Fetch downloads a resolved artifact and verifies size and SHA-256.
func Fetch(ctx context.Context, client Doer, art Artifact) ([]byte, error) {
	return download(ctx, client, art)
}
