package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	usageRecentShow = 20
	usageLogRows    = 200
	usageLastSeen   = 48 * time.Hour
	usageDayLayout  = "2006-01-02"
	// usageCustomDays is the longest range a custom period may span, in days.
	usageCustomDays = 90
)

var (
	usageDays = map[string]int{"7d": 7, "30d": 30, "60d": 60}
	// errUsageStore is answered with the route's own 500 string.
	errUsageStore = errors.New("usage: the analytics store is not open")
)

// UsageReader is the part of the analytics store the usage pages read. keys
// narrows an answer to a standard user's keys; nil means every key.
type UsageReader interface {
	Sums(ctx context.Context, from, to time.Time, hourly bool, keys []string) ([]analytics.Sum, error)
	Buckets(ctx context.Context, from, to time.Time, hourly bool, keys []string) ([]analytics.Bucket, error)
	LastSeen(ctx context.Context, since time.Time, keys []string) (map[analytics.Dims]time.Time, error)
	Recent(ctx context.Context, from, to time.Time, limit int, keys []string) ([]analytics.Request, error)
	RecentBefore(ctx context.Context, from, to time.Time, limit int, keys []string, cursor analytics.Cursor) ([]analytics.Request, error)
	RecentServed(ctx context.Context, limit int, keys []string) ([]analytics.Request, error)
	UnknownCosts(ctx context.Context, from, to time.Time, keys []string) (int64, error)
	Providers(ctx context.Context, keys []string) ([]string, error)
}

// Usage serves the dashboard's usage pages over the analytics store
// and the live in-flight table.
type Usage struct {
	Analytics func() UsageReader
	// Flushed counts the usage batches written so far; the feed resends the
	// recent list when it moves.
	Flushed  func() uint64
	DB       func() *repository.Store
	Registry *upstream.Registry
	Inflight *health.Inflight
	// Quota answers the per-connection reads and the reset routes; nil when no
	// reader is wired.
	Quota func() QuotaReader
	Log   redactor.Log
	// Users holds the standard-user accounts, so a user's read is narrowed to
	// the keys assigned to them. Nil leaves every read unscoped.
	Users server.KeyLister
	// Loc and Now pin the clock in a test; nil reads time.Local and time.Now.
	Loc         *time.Location
	Now         func() time.Time
	every, beat time.Duration
}

type usageProviderEntry struct {
	usageTotals
	// Name is what the chart and the topology print; the map key stays the id
	// a provider page is reached by.
	Name string `json:"name,omitempty"`
}

// usageTotals is the counter set every usage map entry carries.
type usageTotals struct {
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"promptTokens"`
	CompletionTokens int64   `json:"completionTokens"`
	CachedTokens     int64   `json:"cachedTokens"`
	Cost             float64 `json:"cost"`
}

type usageModelEntry struct {
	usageTotals
	RawModel string `json:"rawModel"`
	Provider string `json:"provider"`
	LastUsed string `json:"lastUsed"`
}

type usageAccountEntry struct {
	usageTotals
	RawModel     string `json:"rawModel"`
	Provider     string `json:"provider"`
	ConnectionID string `json:"connectionId"`
	AccountName  string `json:"accountName"`
	LastUsed     string `json:"lastUsed"`
}

type usageKeyEntry struct {
	usageTotals
	RawModel     string `json:"rawModel"`
	Provider     string `json:"provider"`
	APIKeyMasked string `json:"apiKeyMasked"`
	KeyName      string `json:"keyName"`
	APIKeyKey    string `json:"apiKeyKey"`
	LastUsed     string `json:"lastUsed"`
}

type usageEndpointEntry struct {
	usageTotals
	Endpoint string `json:"endpoint"`
	RawModel string `json:"rawModel"`
	Provider string `json:"provider"`
	LastUsed string `json:"lastUsed"`
}

type usagePending struct {
	ByModel   map[string]int            `json:"byModel"`
	ByAccount map[string]map[string]int `json:"byAccount"`
}

type usageActive struct {
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Count    int    `json:"count"`
}

type usageRecent struct {
	Timestamp        string `json:"timestamp"`
	Model            string `json:"model"`
	Provider         string `json:"provider"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	CachedTokens     int64  `json:"cachedTokens"`
	Status           string `json:"status"`
}

type usageStats struct {
	TotalRequests         int64                         `json:"totalRequests"`
	TotalPromptTokens     int64                         `json:"totalPromptTokens"`
	TotalCompletionTokens int64                         `json:"totalCompletionTokens"`
	TotalCachedTokens     int64                         `json:"totalCachedTokens"`
	TotalCost             float64                       `json:"totalCost"`
	UnknownCostRequests   int64                         `json:"unknownCostRequests"`
	ByProvider            map[string]usageProviderEntry `json:"byProvider"`
	ByModel               map[string]usageModelEntry    `json:"byModel"`
	ByAccount             map[string]usageAccountEntry  `json:"byAccount"`
	ByAPIKey              map[string]usageKeyEntry      `json:"byApiKey"`
	ByEndpoint            map[string]usageEndpointEntry `json:"byEndpoint"`
	Pending               usagePending                  `json:"pending"`
	ActiveRequests        []usageActive                 `json:"activeRequests"`
	RecentRequests        []usageRecent                 `json:"recentRequests"`
	ErrorProvider         string                        `json:"errorProvider"`
}

type usageChartPoint struct {
	Label    string  `json:"label"`
	Tokens   int64   `json:"tokens"`
	Cost     float64 `json:"cost"`
	Requests int64   `json:"requests"`
}

// usageWindow is one period resolved to the moment it starts and the rollup it
// reads. to is the first moment it no longer holds; zero leaves it open, which
// is every preset.
type usageWindow struct {
	key   string
	from  time.Time
	to    time.Time
	hours bool
}

func (h *Usage) loc() *time.Location {
	if h.Loc != nil {
		return h.Loc
	}
	return time.Local
}

func (h *Usage) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// midnight is the start of today in the reporting zone.
func (h *Usage) midnight() time.Time {
	n := h.now().In(h.loc())
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, h.loc())
}

func (h *Usage) window(period string) (usageWindow, bool) {
	switch period {
	case "today":
		return usageWindow{key: period, from: h.midnight(), hours: true}, true
	case "24h":
		return usageWindow{key: period, from: h.now().UTC().Truncate(time.Hour).Add(-23 * time.Hour), hours: true}, true
	case "7d", "30d", "60d":
		return usageWindow{key: period, from: h.midnight().AddDate(0, 0, -(usageDays[period] - 1))}, true
	case "all":
		return usageWindow{key: period}, true
	}
	return usageWindow{}, false
}

// customWindow resolves a start and an end day, each as YYYY-MM-DD in the
// reporting zone and both included. An end after today reads as today, because
// a browser in a zone ahead of the server's can pick a day the server has not
// reached.
func (h *Usage) customWindow(fromRaw, toRaw string) (usageWindow, bool) {
	from, err := time.ParseInLocation(usageDayLayout, strings.TrimSpace(fromRaw), h.loc())
	if err != nil {
		return usageWindow{}, false
	}
	last, err := time.ParseInLocation(usageDayLayout, strings.TrimSpace(toRaw), h.loc())
	if err != nil {
		return usageWindow{}, false
	}
	today := h.midnight()
	last = minTime(last, today)
	if from.After(last) || last.After(from.AddDate(0, 0, usageCustomDays-1)) {
		return usageWindow{}, false
	}
	return usageWindow{key: "custom", from: from, to: last.AddDate(0, 0, 1)}, true
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// requested resolves the period a request names, or fallback when it names
// none. A refusal carries the message to answer with.
func (h *Usage) requested(c *gin.Context, fallback string) (usageWindow, string, bool) {
	period := strings.TrimSpace(c.Query("period"))
	if period == "" {
		period = fallback
	}
	if period == "custom" {
		w, ok := h.customWindow(c.Query("from"), c.Query("to"))
		if !ok {
			return usageWindow{}, "Invalid date range", false
		}
		return w, "", true
	}
	w, ok := h.window(period)
	if !ok {
		return usageWindow{}, "Invalid period", false
	}
	return w, "", true
}

func (h *Usage) reader() UsageReader {
	if h.Analytics == nil {
		return nil
	}
	return h.Analytics()
}

// scope is the key ids a standard user may read, or nil for the admin. A user
// with no keys reads zero, never everything. No session means a local request
// let through with login off, which the guard treats as the admin.
func (h *Usage) scope(c *gin.Context) ([]string, bool) {
	who, ok := server.SessionFrom(c)
	var session *auth.Session
	if ok {
		session = &who
	}
	var lister server.KeyLister
	if h.Users != nil {
		lister = h.Users
	}
	keys, _, err := server.ScopedKeys(c.Request.Context(), session, lister)
	if err != nil {
		storageDown(c)
		return nil, false
	}
	return keys, true
}

func (h *Usage) failed(c *gin.Context, route string, msg string, err error) {
	// A client that navigated away or reloaded abandons its poll; that is not a
	// fault of ours and a page that polls would fill the log with it.
	if h.Log != nil && err != nil && !errors.Is(err, context.Canceled) {
		h.Log.Warnf("usage: %s: %v", route, err)
	}
	flat(c, http.StatusInternalServerError, msg)
}

// Stats answers GET /api/usage/stats over the requested period.
func (h *Usage) Stats(c *gin.Context) {
	w, msg, ok := h.requested(c, "7d")
	if !ok {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	h.stats(c, w, "Failed to fetch usage stats")
}

// History answers GET /api/usage/history with the all-time totals.
func (h *Usage) History(c *gin.Context) {
	w, _ := h.window("all")
	h.stats(c, w, "Failed to fetch usage stats")
}

func (h *Usage) stats(c *gin.Context, w usageWindow, msg string) {
	keys, ok := h.scope(c)
	if !ok {
		return
	}
	out, err := h.build(c.Request.Context(), w, keys)
	if err != nil {
		h.failed(c, "stats", msg, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// Chart answers GET /api/usage/chart with one point per hour or day.
func (h *Usage) Chart(c *gin.Context) {
	keys, ok := h.scope(c)
	if !ok {
		return
	}
	w, msg, ok := h.requested(c, "7d")
	if !ok {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	out, err := h.chart(c.Request.Context(), w, keys)
	if err != nil {
		h.failed(c, "chart", "Failed to fetch chart data", err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// Logs answers GET /api/usage/logs with the newest rows as one line each.
func (h *Usage) Logs(c *gin.Context) {
	st := h.reader()
	if st == nil {
		h.failed(c, "logs", "Failed to fetch logs", errUsageStore)
		return
	}
	keys, ok := h.scope(c)
	if !ok {
		return
	}
	w, msg, ok := h.requested(c, "7d")
	if !ok {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	rc := c.Request.Context()
	var before *analytics.Cursor
	if raw := strings.TrimSpace(c.Query("before")); raw != "" {
		cursor, ok := parseLogCursor(raw)
		if !ok {
			flat(c, http.StatusBadRequest, "Invalid cursor")
			return
		}
		before = &cursor
	}
	var rows []analytics.Request
	var err error
	if before != nil {
		rows, err = st.RecentBefore(rc, w.from, w.to, usageLogRows, keys, *before)
	} else {
		rows, err = st.Recent(rc, w.from, w.to, usageLogRows, keys)
	}
	if err != nil {
		h.failed(c, "logs", "Failed to fetch logs", err)
		return
	}
	var accounts map[string]string
	if keys == nil {
		accounts = accountNames(rc, h.store())
	}
	nodes := nodeNames(rc, h.store())
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, usageLogLine(r, logProvider(r.Provider, nodes), accounts[r.ConnectionID], h.loc()))
	}
	// A full page may have a row after it; a short one is the end of the log.
	if len(rows) == usageLogRows {
		last := rows[len(rows)-1]
		c.Header("X-Next-Cursor", strconv.FormatInt(last.Time.UnixMilli(), 10)+"-"+strconv.FormatInt(last.ID, 10))
	}
	c.JSON(http.StatusOK, lines)
}

// Providers answers GET /api/usage/providers with every provider the store has
// served, for the filter.
func (h *Usage) Providers(c *gin.Context) {
	st := h.reader()
	if st == nil {
		h.failed(c, "providers", "Failed to fetch providers", errUsageStore)
		return
	}
	rc := c.Request.Context()
	keys, ok := h.scope(c)
	if !ok {
		return
	}
	ids, err := st.Providers(rc, keys)
	if err != nil {
		h.failed(c, "providers", "Failed to fetch providers", err)
		return
	}
	nodes := nodeNames(rc, h.store())
	out := make([]gin.H, 0, len(ids))
	for _, id := range ids {
		out = append(out, gin.H{"id": id, "name": h.providerName(id, nodes)})
	}
	c.JSON(http.StatusOK, gin.H{"providers": out})
}

// ActiveProviders answers GET /api/usage/active-providers: how many providers
// have a request running now. The period is validated and echoed, not read.
func (h *Usage) ActiveProviders(c *gin.Context) {
	w, msg, ok := h.requested(c, "today")
	if !ok {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	seen := map[string]bool{}
	for _, a := range h.Inflight.Active() {
		seen[a.Provider] = true
	}
	c.JSON(http.StatusOK, gin.H{"period": w.key, "activeProviders": len(seen)})
}

func (h *Usage) build(ctx context.Context, w usageWindow, keys []string) (usageStats, error) {
	st := h.reader()
	if st == nil {
		return usageStats{}, errUsageStore
	}
	sums, err := st.Sums(ctx, w.from, w.to, w.hours, keys)
	if err != nil {
		return usageStats{}, err
	}
	// A range that ended in the past holds no request the last two days saw, so
	// a "last used" time from them would sit outside it. One that reaches today
	// does, and shows the exact time as the preset does.
	var seen map[analytics.Dims]time.Time
	if w.to.IsZero() || w.to.After(h.now()) {
		if seen, err = st.LastSeen(ctx, h.now().Add(-usageLastSeen), keys); err != nil {
			return usageStats{}, err
		}
	}
	unknown, err := st.UnknownCosts(ctx, w.from, w.to, keys)
	if err != nil {
		return usageStats{}, err
	}
	nodes := nodeNames(ctx, h.store())
	// The operator's upstream accounts are not a standard user's to see: their
	// usage is by key, and an account's name or address is the operator's.
	var accounts map[string]string
	if keys == nil {
		accounts = accountNames(ctx, h.store())
	}
	names := usageNames{accounts: accounts, keys: keyNames(ctx, h.store()), scoped: keys != nil}

	out := usageStats{
		ByProvider:          map[string]usageProviderEntry{},
		ByModel:             map[string]usageModelEntry{},
		ByAccount:           map[string]usageAccountEntry{},
		ByAPIKey:            map[string]usageKeyEntry{},
		ByEndpoint:          map[string]usageEndpointEntry{},
		ActiveRequests:      []usageActive{},
		RecentRequests:      []usageRecent{},
		UnknownCostRequests: unknown,
	}
	for _, s := range sums {
		last := s.Last
		if at, ok := seen[s.Dims]; ok && at.After(last) {
			last = at
		}
		names.provider = h.providerName(s.Provider, nodes)
		out.add(s, names, last.UTC().Format("2006-01-02T15:04:05.000Z"))
	}

	// The in-flight table holds no key id, so a standard user's page omits it
	// rather than showing every account's live requests.
	if keys == nil {
		out.Pending, out.ActiveRequests = h.live(accounts)
		out.ErrorProvider = h.Inflight.ErrorProvider()
	}

	recent, err := h.recent(ctx, keys)
	if err != nil {
		return usageStats{}, err
	}
	out.RecentRequests = recent
	return out, nil
}

// usageNames are the display names one sum is filed under.
type usageNames struct {
	accounts map[string]string
	keys     map[string]usageKeyName
	// scoped is a standard user's read: no connection is named or identified.
	scoped bool
	// provider is the current sum's provider, as the page names it.
	provider string
}

// add files one sum under each of the page's groupings. stamp is when the sum
// was last used.
func (u *usageStats) add(s analytics.Sum, n usageNames, stamp string) {
	t := usageTotals{Requests: s.Requests, PromptTokens: s.Prompt, CompletionTokens: s.Completion, CachedTokens: s.Cached, Cost: s.Cost}
	provider := n.provider

	v := u.ByProvider[s.Provider]
	v.add(t)
	v.Name = provider
	u.ByProvider[s.Provider] = v
	u.TotalRequests += t.Requests
	u.TotalPromptTokens += t.PromptTokens
	u.TotalCompletionTokens += t.CompletionTokens
	u.TotalCachedTokens += t.CachedTokens
	u.TotalCost += t.Cost

	mk := s.Model + " (" + s.Provider + ")"
	m := u.ByModel[mk]
	m.usageTotals.add(t)
	m.RawModel, m.Provider, m.LastUsed = s.Model, provider, stamp
	u.ByModel[mk] = m

	name, connection := n.accounts[s.ConnectionID], s.ConnectionID
	if n.scoped {
		connection = ""
	}
	ak := s.Model + " (" + provider + " - " + name + ")"
	a := u.ByAccount[ak]
	a.usageTotals.add(t)
	a.RawModel, a.Provider, a.ConnectionID, a.AccountName, a.LastUsed = s.Model, provider, connection, name, stamp
	u.ByAccount[ak] = a

	k := usageKeyName{}
	if s.APIKeyID == identity.Probe().ID {
		probe := identity.Probe()
		k = usageKeyName{name: probe.Name, masked: probe.ID}
	} else if stored, ok := n.keys[s.APIKeyID]; ok {
		k = stored
	} else if s.APIKeyID != "" {
		short := text.CutBytes(s.APIKeyID, 8)
		k = usageKeyName{name: short, masked: short}
	}
	keyKey := "local-no-key"
	if s.APIKeyID != "" {
		keyKey = s.APIKeyID
	} else {
		k = usageKeyName{name: "Local (No API Key)"}
	}
	kk := keyKey + "|" + s.Model + "|" + providerOr(s.Provider)
	ke := u.ByAPIKey[kk]
	ke.usageTotals.add(t)
	ke.RawModel, ke.Provider, ke.LastUsed = s.Model, provider, stamp
	ke.APIKeyKey, ke.APIKeyMasked, ke.KeyName = keyKey, k.masked, k.name
	u.ByAPIKey[kk] = ke

	ek := s.Endpoint + "|" + s.Model + "|" + providerOr(s.Provider)
	e := u.ByEndpoint[ek]
	e.usageTotals.add(t)
	e.Endpoint, e.RawModel, e.Provider, e.LastUsed = s.Endpoint, s.Model, provider, stamp
	u.ByEndpoint[ek] = e
}

// recent is the newest finished rows the page shows, newest first.
func (h *Usage) recent(ctx context.Context, keys []string) ([]usageRecent, error) {
	st := h.reader()
	if st == nil {
		return []usageRecent{}, errUsageStore
	}
	rows, err := st.RecentServed(ctx, usageRecentShow, keys)
	if err != nil {
		return nil, err
	}
	out := make([]usageRecent, 0, len(rows))
	for _, r := range rows {
		out = append(out, usageRecent{
			Timestamp: r.Time.UTC().Format("2006-01-02T15:04:05.000Z"), Model: r.Model,
			Provider: r.Provider, PromptTokens: r.Prompt, CompletionTokens: r.Completion,
			CachedTokens: r.Cached, Status: usageStatus(r),
		})
	}
	return out, nil
}

func (h *Usage) live(accounts map[string]string) (usagePending, []usageActive) {
	pending := usagePending{ByModel: map[string]int{}, ByAccount: map[string]map[string]int{}}
	active := []usageActive{}
	for _, s := range h.Inflight.Active() {
		key := s.Model + " (" + s.Provider + ")"
		pending.ByModel[key] += s.Count
		if pending.ByAccount[s.ConnectionID] == nil {
			pending.ByAccount[s.ConnectionID] = map[string]int{}
		}
		pending.ByAccount[s.ConnectionID][key] += s.Count
		name := accounts[s.ConnectionID]
		if name == "" && s.ConnectionID != "" {
			name = connectionAccount(repository.Connection{ID: s.ConnectionID})
		}
		active = append(active, usageActive{Model: s.Model, Provider: s.Provider, Account: name, Count: s.Count})
	}
	return pending, active
}

func (h *Usage) chart(ctx context.Context, w usageWindow, keys []string) ([]usageChartPoint, error) {
	st := h.reader()
	if st == nil {
		return nil, errUsageStore
	}
	buckets, err := st.Buckets(ctx, w.from, w.to, w.hours, keys)
	if err != nil {
		return nil, err
	}
	loc := h.loc()
	if w.hours {
		by := make(map[int64]analytics.Bucket, len(buckets))
		for _, b := range buckets {
			by[b.Start.UnixMilli()] = b
		}
		begin := w.from.UTC().Truncate(time.Hour)
		out := make([]usageChartPoint, 0, 24)
		for i := range 24 {
			t := begin.Add(time.Duration(i) * time.Hour)
			b := by[t.UnixMilli()]
			out = append(out, usageChartPoint{Label: t.In(loc).Format("15:04"), Tokens: b.Tokens, Cost: b.Cost, Requests: b.Requests})
		}
		return out, nil
	}

	// A daily rollup row starts at its local midnight and an hour is folded into
	// the local date it fell on, so both read the date in the server's zone.
	days := map[string]*usageChartPoint{}
	for _, b := range buckets {
		key := b.Start.In(loc).Format(usageDayLayout)
		p := days[key]
		if p == nil {
			p = &usageChartPoint{Label: usageDayLabel(key, loc)}
			days[key] = p
		}
		p.Tokens += b.Tokens
		p.Cost += b.Cost
		p.Requests += b.Requests
	}

	var labels []string
	if w.key == "custom" {
		for d := w.from; d.Before(w.to); d = d.AddDate(0, 0, 1) {
			labels = append(labels, d.Format(usageDayLayout))
		}
	} else if n, ok := usageDays[w.key]; ok {
		mid := h.midnight()
		for i := n - 1; i >= 0; i-- {
			labels = append(labels, mid.AddDate(0, 0, -i).Format(usageDayLayout))
		}
	} else {
		if len(days) == 0 {
			return []usageChartPoint{}, nil
		}
		first := ""
		for k := range days {
			if first == "" || k < first {
				first = k
			}
		}
		d, err := time.ParseInLocation(usageDayLayout, first, loc)
		if err != nil {
			return nil, err
		}
		today := h.midnight()
		for !d.After(today) {
			labels = append(labels, d.Format(usageDayLayout))
			d = d.AddDate(0, 0, 1)
		}
	}
	out := make([]usageChartPoint, 0, len(labels))
	for _, k := range labels {
		if p := days[k]; p != nil {
			out = append(out, *p)
		} else {
			out = append(out, usageChartPoint{Label: usageDayLabel(k, loc)})
		}
	}
	return out, nil
}

// live field holders

func (t *usageTotals) add(o usageTotals) {
	t.Requests += o.Requests
	t.PromptTokens += o.PromptTokens
	t.CompletionTokens += o.CompletionTokens
	t.CachedTokens += o.CachedTokens
	t.Cost += o.Cost
}

func (h *Usage) store() *repository.Store { return storeOf(h.DB) }

func (h *Usage) providerName(raw string, nodes map[string]string) string {
	if name, ok := nodes[raw]; ok {
		return name
	}
	if h.Registry != nil {
		if id, ok := h.Registry.Resolve(raw); ok {
			if e, ok := h.Registry.ByID(id); ok && strings.TrimSpace(e.Display.Name) != "" {
				return strings.TrimSpace(e.Display.Name)
			}
		}
	}
	return raw
}

// logProvider is the provider a log line names: a provider node by its own
// name, and a registry provider by the id the reference upper-cases.
func logProvider(raw string, nodes map[string]string) string {
	if name := strings.TrimSpace(nodes[raw]); name != "" {
		return name
	}
	return strings.ToUpper(raw)
}

// usageStatus is the recent list's word for a finished request.
func usageStatus(r analytics.Request) string {
	if r.Status < 400 {
		return servedStatus(r)
	}
	if r.ErrorClass != "" && r.ErrorClass != "none" {
		return r.ErrorClass
	}
	return strconv.FormatInt(r.Status, 10)
}

// servedStatus is the word for a request that was answered: "ok", or the reason
// an answer is short when the upstream's filter cut it.
func servedStatus(r analytics.Request) string {
	if r.ErrorClass == "content_filter" {
		return r.ErrorClass
	}
	return "ok"
}

func usageLogLine(r analytics.Request, provider, account string, loc *time.Location) string {
	status := servedStatus(r)
	if r.Status >= 400 {
		// The code alone cannot tell a spent key budget from a provider's pace;
		// the class beside it can.
		status = strconv.FormatInt(r.Status, 10)
		if r.ErrorClass != "" && r.ErrorClass != "none" {
			status += " " + r.ErrorClass
		}
	} else if r.ErrorClass == "content_filter" {
		status = strconv.FormatInt(r.Status, 10) + " " + status
	}
	line := fmt.Sprintf("%s | %s | %s | %s | %s | %d | %d | %s",
		r.Time.In(loc).Format("02-01-2006 15:04:05"),
		usageField(r.Model), usageField(provider), usageField(account), usageField(r.APIKeyName),
		r.Prompt, r.Completion, status)
	// Two trailing fields, each present only when something acted, in the
	// reference's order: the skills, then the token savers.
	if r.Skills != "" {
		line += " | " + usageField(r.Skills)
	}
	if r.Savers != "" {
		line += " | " + usageField(r.Savers)
	}
	return line
}

// parseLogCursor reads the "<ms>-<id>" position a page ended at.
func parseLogCursor(raw string) (analytics.Cursor, bool) {
	ts, id, ok := strings.Cut(raw, "-")
	if !ok {
		return analytics.Cursor{}, false
	}
	millis, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || millis <= 0 {
		return analytics.Cursor{}, false
	}
	row, err := strconv.ParseInt(id, 10, 64)
	if err != nil || row < 0 {
		return analytics.Cursor{}, false
	}
	return analytics.Cursor{TS: millis, ID: row}, true
}

func usageField(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func usageDayLabel(key string, loc *time.Location) string {
	if d, err := time.ParseInLocation(usageDayLayout, key, loc); err == nil {
		return d.Format("Jan 2")
	}
	return key
}

// providerOr names a provider a row left empty, so a map key stays readable.
func providerOr(p string) string {
	if p == "" {
		return "unknown"
	}
	return p
}
