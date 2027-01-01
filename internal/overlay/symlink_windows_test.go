package overlay

import (
	"os"
	"strings"
	"sync"
	"testing"
)

// Launches for one account check the same overlay at the same moment. Each must pass:
// with one shared probe name, one launch's link made another's fail with "already
// exists", and that launch stopped.
func TestCheckSymlinksSideBySide(t *testing.T) {
	dir := t.TempDir()
	if err := checkSymlinks(dir); err != nil {
		if strings.Contains(err.Error(), "Developer Mode") {
			t.Skip("this user cannot create symbolic links")
		}
		t.Fatal(err)
	}
	// What an earlier version left behind does not get in the way, and goes.
	if err := os.Symlink(dir, dir+`\.aiq-symlink-probe`); err != nil {
		t.Fatal(err)
	}
	const launches, rounds = 16, 50
	errs := make(chan error, launches*rounds)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < launches; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < rounds; j++ {
				if err := checkSymlinks(dir); err != nil {
					errs <- err
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	failed := 0
	for err := range errs {
		if failed++; failed == 1 {
			t.Errorf("a probe failed beside another: %v", err)
		}
	}
	if failed > 1 {
		t.Errorf("%d of %d probes failed", failed, launches*rounds)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		t.Errorf("a probe stayed in the overlay: %s", e.Name())
	}
}
