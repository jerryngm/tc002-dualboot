package packages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrMissingDigest: the release API did not publish a sha256 digest for the asset.
var ErrMissingDigest = errors.New("release asset has no published sha256 digest")

const (
	githubAPI      = "https://api.github.com/repos/"
	githubDownload = "https://github.com/"
	maxReleaseJSON = 1 << 20
)

type githubRelease struct {
	TagName    string        `json:"tag_name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
}

type githubAsset struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	Digest      string `json:"digest"`
	DownloadURL string `json:"browser_download_url"`
}

// Artifact is the identity of one downloaded release asset. It is bound to the
// displayed plan: the same values are shown to the user and re-checked before
// staging.
type Artifact struct {
	Repo      string `json:"repo"`
	Tag       string `json:"tag"`
	AssetID   int64  `json:"assetId"`
	AssetName string `json:"assetName"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
}

// Doer is the HTTP client surface used for resolution; tests inject fakes.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// DefaultDoer is used when a resolver is given a nil client.
var DefaultDoer Doer = &http.Client{Timeout: 2 * time.Minute}

// fetchRelease reads release metadata. tag "" selects the latest release.
func fetchRelease(ctx context.Context, client Doer, repo, tag string) (*githubRelease, error) {
	url := githubAPI + repo + "/releases/latest"
	if tag != "" {
		url = githubAPI + repo + "/releases/tags/" + tag
	}
	body, err := httpGet(ctx, client, url, maxReleaseJSON)
	if err != nil {
		return nil, fmt.Errorf("fetch %s release metadata: %w", repo, err)
	}
	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("parse %s release metadata: %w", repo, err)
	}
	if rel.Draft || rel.Prerelease {
		return nil, fmt.Errorf("%w: %s %s", ErrDraftOrPrerelease, repo, rel.TagName)
	}
	if rel.TagName == "" {
		return nil, fmt.Errorf("%s release metadata has no tag", repo)
	}
	if tag != "" && normalizeTag(rel.TagName) != normalizeTag(tag) {
		return nil, fmt.Errorf("%s release tag %q does not match requested %q", repo, rel.TagName, tag)
	}
	return &rel, nil
}

// assetArtifact validates the published metadata for one asset.
func assetArtifact(repo string, rel *githubRelease, a githubAsset, maxSize int64) (Artifact, error) {
	digest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(a.Digest)), "sha256:")
	if !ok || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		return Artifact{}, fmt.Errorf("%w: %s", ErrMissingDigest, a.Name)
	}
	if a.Size <= 0 || a.Size > maxSize {
		return Artifact{}, fmt.Errorf("%w: %s listed size %d (limit %d)", ErrBoundExceeded, a.Name, a.Size, maxSize)
	}
	prefix := githubDownload + repo + "/releases/download/"
	if !strings.HasPrefix(a.DownloadURL, prefix) {
		return Artifact{}, fmt.Errorf("%s: unexpected download URL %q", a.Name, a.DownloadURL)
	}
	return Artifact{
		Repo: repo, Tag: rel.TagName, AssetID: a.ID, AssetName: a.Name,
		Size: a.Size, SHA256: digest, URL: a.DownloadURL,
	}, nil
}

// download fetches an artifact and checks size and digest before returning it.
func download(ctx context.Context, client Doer, art Artifact) ([]byte, error) {
	data, err := httpGet(ctx, client, art.URL, art.Size)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", art.AssetName, err)
	}
	if err := art.Check(data); err != nil {
		return nil, err
	}
	return data, nil
}

// Check verifies data against the artifact's size and SHA-256.
func (a Artifact) Check(data []byte) error {
	if int64(len(data)) != a.Size {
		return fmt.Errorf("%w: %s size %d, expected %d", ErrDigestMismatch, a.AssetName, len(data), a.Size)
	}
	if got := sha256Hex(data); got != a.SHA256 {
		return fmt.Errorf("%w: %s sha256 %s, expected %s", ErrDigestMismatch, a.AssetName, got, a.SHA256)
	}
	return nil
}

func httpGet(ctx context.Context, client Doer, url string, limit int64) ([]byte, error) {
	if client == nil {
		client = DefaultDoer
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrBoundExceeded, limit)
	}
	return data, nil
}

func normalizeTag(tag string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tag)), "v")
}
