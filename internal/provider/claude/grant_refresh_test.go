package claude

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// tokenEndpoint is a token endpoint that spends a refresh token on use, as
// the real one does: a second refresh with the same token is refused.
func tokenEndpoint(t *testing.T) (spent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var used []string
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	httpClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Token string `json:"refresh_token"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		reply := func(code int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}
		for _, u := range used {
			if u == req.Token {
				return reply(400, `{"error":"invalid_grant"}`)
			}
		}
		used = append(used, req.Token)
		n := len(used)
		return reply(200, fmt.Sprintf(`{"access_token":"access-%d","refresh_token":"refresh-%d","expires_in":28800}`, n, n))
	})}
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), used...) }
}

func expiredGrant(t *testing.T) string {
	t.Helper()
	g := &Grant{}
	g.OAuth.AccessToken, g.OAuth.RefreshToken = "access-0", "refresh-0"
	g.OAuth.ExpiresAt = time.Now().Add(-time.Minute).UnixMilli()
	path := GrantPath(t.TempDir())
	if err := SaveGrant(path, g); err != nil {
		t.Fatal(err)
	}
	return path
}

// The daemon's poll, aiq status --refresh and aiq doctor can find the same
// grant about to expire at once. One refreshes it; the rest use the result.
func TestGrantIsRefreshedOnce(t *testing.T) {
	spent := tokenEndpoint(t)
	path := expiredGrant(t)
	var wg sync.WaitGroup
	errs := make([]error, 6)
	tokens := make([]string, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g, err := freshGrant(path, time.Now())
			if errs[i] = err; err == nil {
				tokens[i] = g.OAuth.AccessToken
			}
		}()
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || tokens[i] != "access-1" {
			t.Errorf("poll %d: token %q, %v", i, tokens[i], errs[i])
		}
	}
	if got := spent(); len(got) != 1 {
		t.Errorf("refresh tokens spent: %v", got)
	}
	if g, err := LoadGrant(path); err != nil || g.OAuth.RefreshToken != "refresh-1" {
		t.Errorf("saved grant: %+v, %v", g, err)
	}
}

// The lock holds between processes, which is where the refreshes meet.
func TestGrantLockHoldsBetweenProcesses(t *testing.T) {
	if path := os.Getenv("AIQ_TEST_GRANT"); path != "" {
		unlock, err := lockGrant(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("locked")
		io.Copy(io.Discard, os.Stdin)
		unlock()
		return
	}
	spent := tokenEndpoint(t)
	path := expiredGrant(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestGrantLockHoldsBetweenProcesses$")
	cmd.Env = append(os.Environ(), "AIQ_TEST_GRANT="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer stdin.Close()
	if line := make([]byte, len("locked")); true {
		if _, err := io.ReadFull(stdout, line); err != nil || string(line) != "locked" {
			t.Fatalf("%q, %v", line, err)
		}
	}
	done := make(chan error, 1)
	go func() { _, err := freshGrant(path, time.Now()); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("refreshed under another process's lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if got := spent(); len(got) != 0 {
		t.Fatalf("refresh tokens spent under the lock: %v", got)
	}
	// The other process refreshed it meanwhile.
	g := &Grant{}
	g.OAuth.AccessToken, g.OAuth.RefreshToken = "access-other", "refresh-other"
	g.OAuth.ExpiresAt = time.Now().Add(time.Hour).UnixMilli()
	if err := writeGrant(path, g); err != nil {
		t.Fatal(err)
	}
	stdin.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := spent(); len(got) != 0 {
		t.Fatalf("refreshed a grant that was fresh again: %v", got)
	}
}
