package media_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	gatewaymedia "github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
	"github.com/dimaskiddo/rllmx/tests/usage"
)

type failRT struct {
	calls int32
	req   *http.Request
}

func (f *failRT) RoundTrip(r *http.Request) (*http.Response, error) {
	atomic.AddInt32(&f.calls, 1)
	f.req = r
	return nil, errors.New("network down")
}

func TestDoOnceSendsOnceWithoutReplayBody(t *testing.T) {
	rt := &failRT{}
	h := gatewaymedia.HTTP{Client: &http.Client{Transport: rt}}
	if _, _, _, err := h.DoOnce(context.Background(), http.MethodPost, "https://x.example/v", map[string]string{"X-Test": "y"}, []byte(`{"a":1}`)); err == nil {
		t.Fatal("expected the transport error")
	}
	if rt.calls != 1 {
		t.Fatalf("transport called %d times", rt.calls)
	}
	if rt.req.GetBody != nil || !rt.req.Close || rt.req.ContentLength != 7 {
		t.Fatalf("request is replayable: GetBody=%v Close=%v CL=%d", rt.req.GetBody != nil, rt.req.Close, rt.req.ContentLength)
	}
}

type onceSpy struct {
	do   int32
	once int32
}

func (s *onceSpy) response() (int, http.Header, []byte, error) {
	return http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"request_id":"r1"}`), nil
}
func (s *onceSpy) Do(context.Context, string, string, map[string]string, []byte) (int, http.Header, []byte, error) {
	atomic.AddInt32(&s.do, 1)
	return s.response()
}
func (s *onceSpy) DoOnce(context.Context, string, string, map[string]string, []byte) (int, http.Header, []byte, error) {
	atomic.AddInt32(&s.once, 1)
	return s.response()
}

var _ media.Client = (*onceSpy)(nil)

func TestVideoCreateUsesTheOnceClient(t *testing.T) {
	spy := &onceSpy{}
	p := newSpyVideoRig(t, spy)
	out := p.Videos(context.Background(), videoCreate("xai/grok-imagine-video"), media.VideoGenerations)
	if out.Status != http.StatusOK || atomic.LoadInt32(&spy.once) != 1 || atomic.LoadInt32(&spy.do) != 0 {
		t.Fatalf("status=%d once=%d do=%d", out.Status, spy.once, spy.do)
	}
	if strings.Contains(string(out.Body), "error") {
		t.Fatalf("%s", out.Body)
	}
}

func newSpyVideoRig(t *testing.T, spy media.Client) *gatewaymedia.Pipeline {
	t.Helper()
	entry := strings.ReplaceAll(videoEntry, "@", "https://xai.example")
	reg, err := upstream.Load(fstest.MapFS{"data/xai.json": {Data: []byte(entry)}}, "data")
	if err != nil {
		t.Fatal(err)
	}
	st := store.Migrated(t)
	if _, err := st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "xai", AuthType: "apikey", Name: "K", Fields: map[string]string{"apiKey": `"KEY"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	return gatewaymedia.New(gatewaymedia.Deps{
		Registry: reg, Adapters: mux.New(mux.Options{}), Client: spy,
		Selector: account.NewSelector(account.SelectorOptions{Conns: st.Connections(), Settings: st.Settings()}),
		Reporter: account.NewReporter(st.Connections(), &tests.Log{}, nil),
		Usage:    &usage.Sink{}, Now: time.Now,
		Connections: st.Connections(),
	})
}
