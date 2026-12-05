package packages

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLiveResolve contacts GitHub. Run with TC002_LIVE=1; skipped otherwise.
func TestLiveResolve(t *testing.T) {
	if os.Getenv("TC002_LIVE") != "1" {
		t.Skip("set TC002_LIVE=1 to query GitHub")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	art, err := ResolveAwtrixRelease(ctx, nil, "")
	if err != nil {
		t.Fatalf("AWTRIX latest: %v", err)
	}
	t.Logf("AWTRIX latest: %+v", art)
	for _, p := range []Pinned{NshboxPinned, AtomicstackPinned} {
		art, err := ResolvePinned(ctx, nil, p)
		if err != nil {
			t.Fatalf("%s: %v", p.Name, err)
		}
		t.Logf("%s: %+v", p.Name, art)
	}
}
