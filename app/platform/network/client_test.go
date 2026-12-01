package network

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A copy that refuses a redirect leaves the client it came from alone, so a
// provider that must not follow one cannot change what every other call does.
func TestNoRedirectCopiesAndNeverMutates(t *testing.T) {
	var reached int
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
	}))
	defer second.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/next", http.StatusFound)
	}))
	defer first.Close()

	shared := NewClient(Options{Allow: mustAllow(t, "127.0.0.1")})
	strict := NoRedirect(shared)

	resp, err := strict.Get(first.URL)
	if err != nil {
		t.Fatalf("%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || reached != 0 {
		t.Fatalf("status %d, next hop reached %d times", resp.StatusCode, reached)
	}

	resp, err = shared.Get(first.URL)
	if err != nil {
		t.Fatalf("%v", err)
	}
	resp.Body.Close()
	if reached != 1 {
		t.Fatalf("the shared client stopped following a redirect: reached %d times", reached)
	}
}
