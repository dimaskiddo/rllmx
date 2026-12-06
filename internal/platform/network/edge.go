package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// edgeFloor is the Edge release this build claims until the first refresh, so a
// host that never reaches the feed still looks like a browser.
const edgeFloor = "158.0.4370.45"

// edgeFeed lists Microsoft's released Edge builds, Stable channel only.
const edgeFeed = "https://edgeupdates.microsoft.com/api/products?view=enterprise&platform=Windows&channel=Stable"

const (
	// A read that never reached the feed is asked once more, so the budget is two
	// attempts; a slow moment on the network costs nothing here, because nothing
	// waits on this job.
	edgeAttempt  = 7 * time.Second
	edgeAttempts = 2
	edgeMaxBytes = 2 << 20
)

var (
	edgeVersionRe = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)
	edgeLive      atomic.Pointer[string]
)

// EdgeUserAgent is the browser this router claims when it reads something that
// is not an LLM provider: the npm registry, the model catalog, a release feed.
func EdgeUserAgent() string {
	v := edgeVersion()
	return "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" +
		majorOf(v) + ".0.0.0 Safari/537.36 Edg/" + v
}

// edgeVersion is the Stable release this build claims.
func edgeVersion() string {
	if p := edgeLive.Load(); p != nil {
		return *p
	}
	return edgeFloor
}

// RefreshEdge reads Microsoft's Stable feed and keeps the newest Windows x64
// release. It reports the version before and after, so a caller logs only a
// move; a failed read keeps the last one and returns its error.
func RefreshEdge(ctx context.Context, client *http.Client) (string, string, error) {
	return readEdge(ctx, client, edgeFeed, edgeAttempt)
}

// readEdge asks the feed, once more when an attempt never reached it, and keeps
// the newest Windows x64 release. A feed that answered is not asked again: it
// would give the same answer.
func readEdge(ctx context.Context, client *http.Client, address string, attempt time.Duration) (string, string, error) {
	from := edgeVersion()
	if client == nil {
		return from, from, errors.New("network: no client for the Edge feed")
	}
	var raw []byte
	var err error
	for range edgeAttempts {
		var retry bool
		raw, retry, err = askEdge(ctx, client, address, attempt)
		if err == nil || !retry || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return from, from, err
	}
	v := newestStableEdge(raw)
	if v == "" {
		return from, from, errors.New("network: the Edge feed names no Windows release")
	}
	if edgeNewer(v, from) {
		edgeLive.Store(&v)
		return from, v, nil
	}
	return from, from, nil
}

// askEdge is one read of the feed. retry says the attempt got no answer at all,
// so another one may; a status, a body past the cap or a cut-off body is the
// feed's own answer and stands.
func askEdge(ctx context.Context, client *http.Client, address string, attempt time.Duration) (raw []byte, retry bool, err error) {
	actx, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, address, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", EdgeUserAgent())
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrBlocked) {
			return nil, false, err
		}
		return nil, true, fmt.Errorf("network: ask the Edge feed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		return nil, false, fmt.Errorf("network: the Edge feed answered %d", resp.StatusCode)
	}
	raw, err = file.ReadCapped(resp.Body, edgeMaxBytes)
	if errors.Is(err, file.ErrTooLarge) {
		return nil, false, errors.New("network: the Edge feed is too large")
	}
	if err != nil {
		return nil, false, fmt.Errorf("network: read the Edge feed: %w", err)
	}
	return raw, false, nil
}

// newestStableEdge is the newest Stable Windows x64 version the feed names.
func newestStableEdge(raw []byte) string {
	best := ""
	gjson.ParseBytes(raw).ForEach(func(_, product gjson.Result) bool {
		if product.Get("Product").String() != "Stable" {
			return true
		}
		product.Get("Releases").ForEach(func(_, rel gjson.Result) bool {
			if rel.Get("Platform").String() == "Windows" && rel.Get("Architecture").String() == "x64" {
				if v := rel.Get("ProductVersion").String(); edgeNewer(v, best) {
					best = v
				}
			}
			return true
		})
		return false
	})
	return best
}

// edgeNewer reports whether a is a valid Edge version above b. An empty or
// malformed b counts as nothing, so the first usable answer always wins.
func edgeNewer(a, b string) bool {
	if !edgeVersionRe.MatchString(a) {
		return false
	}
	return b == "" || !edgeVersionRe.MatchString(b) || text.CompareVersions(a, b) > 0
}

func majorOf(v string) string {
	if i := strings.IndexByte(v, '.'); i > 0 {
		return v[:i]
	}
	return v
}
