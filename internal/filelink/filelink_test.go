package filelink

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseOriginTable(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		bad             bool
	}{
		{name: "empty is off", raw: "", want: ""},
		{name: "https origin", raw: "https://files.example.com", want: "https://files.example.com"},
		{name: "https origin with port", raw: "https://files.example.com:8443", want: "https://files.example.com:8443"},
		{name: "http", raw: "http://files.example.com", bad: true},
		{name: "no scheme", raw: "files.example.com", bad: true},
		{name: "missing host", raw: "https://", bad: true},
		{name: "root path", raw: "https://files.example.com/", bad: true},
		{name: "path", raw: "https://files.example.com/files", bad: true},
		{name: "query", raw: "https://files.example.com/?x=1", bad: true},
		{name: "empty query", raw: "https://files.example.com?", bad: true},
		{name: "fragment", raw: "https://files.example.com/#x", bad: true},
		{name: "empty fragment marker", raw: "https://files.example.com/#", bad: true},
		{name: "empty hostname with port", raw: "https://:443", bad: true},
		{name: "empty port", raw: "https://files.example.com:", bad: true},
		{name: "user", raw: "https://user@files.example.com", bad: true},
		{name: "bad port", raw: "https://files.example.com:bad", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseOrigin(tc.raw)
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_FILE_LINK_ORIGIN") {
					t.Fatalf("ParseOrigin(%q) err=%v, want one naming the setting", tc.raw, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ParseOrigin(%q)=%q, %v; want %q", tc.raw, got, err, tc.want)
			}
		})
	}
}

func tokenFromURL(t *testing.T, short string) string {
	t.Helper()
	const prefix = "https://files.example.com/f/"
	if !strings.HasPrefix(short, prefix) {
		t.Fatalf("short link %q does not start with %q", short, prefix)
	}
	return strings.TrimPrefix(short, prefix)
}

func TestMintedTokensUseTheAlphabetAndCheckCharacter(t *testing.T) {
	for range 100 {
		token, err := mintToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(token) != tokenLen {
			t.Fatalf("token %q length=%d", token, len(token))
		}
		for _, c := range token {
			if !strings.ContainsRune(alphabet, c) {
				t.Fatalf("token %q carries %q outside the alphabet", token, c)
			}
		}
		if normalized, ok := parseToken(token); !ok || normalized != token {
			t.Fatalf("minted token %q did not parse", token)
		}
		if normalized, ok := parseToken(strings.ToUpper(token)); !ok || normalized != token {
			t.Fatalf("upper-case form of %q did not fold to lower case", token)
		}
	}
}

func TestLiveCapAndExpiryUseTheInjectedClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	links := New("https://files.example.com", func() time.Time { return now })
	for i := range MaxLive {
		if _, ok, err := links.Create(fmt.Sprintf("%064x", i+1)); err != nil || !ok {
			t.Fatalf("link %d: ok=%v err=%v", i+1, ok, err)
		}
	}
	if _, ok, err := links.Create(fmt.Sprintf("%064x", MaxLive+1)); err != nil || ok {
		t.Fatalf("%dst link: ok=%v err=%v, want a full-table fallback", MaxLive+1, ok, err)
	}
	now = now.Add(TTL)
	if _, ok, err := links.Create(fmt.Sprintf("%064x", MaxLive+2)); err != nil || !ok {
		t.Fatalf("after expiry: ok=%v err=%v, want a short link again", ok, err)
	}
}

func TestConcurrentCreateAndLookup(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	links := New("https://files.example.com", func() time.Time { return now })
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				sha := fmt.Sprintf("%064x", worker*1000+i+1)
				short, ok, err := links.Create(sha)
				if err != nil || !ok {
					t.Errorf("create: ok=%v err=%v", ok, err)
					return
				}
				token := strings.TrimPrefix(short, "https://files.example.com/f/")
				if got, result := links.Lookup(token); result != LookupOK || got.SHA256 != sha {
					t.Errorf("lookup sha=%q result=%d, want %q ok", got.SHA256, result, sha)
					return
				}
			}
		}()
	}
	wg.Wait()
}
