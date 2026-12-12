package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// maxKeyLife bounds an expiry, so a typed year cannot set a date nobody meant.
const maxKeyLife = 366 * 24 * time.Hour

// storedExpiry reads a client's expiry into the stored form. An empty value
// clears it; anything else must be a time in the future within maxKeyLife.
func storedExpiry(raw string, now time.Time) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return "", errors.New("the expiry must be an RFC 3339 time")
	}
	if !at.After(now) {
		return "", errors.New("the expiry must be in the future")
	}
	if at.After(now.Add(maxKeyLife)) {
		return "", errors.New("the expiry must be within a year")
	}
	return dialect.FormatTimestamp(at), nil
}

// keyRules bound what a key body carries; the name's charset and its being
// required stay with auth.ValidName, which the CLI uses too.
var keyRules = map[string]any{
	"name":  "bail|sometimes|nullable|string|max_bytes:64|printable",
	"owner": "bail|sometimes|nullable|string|max_bytes:64|printable",
}

// Keys answers the API-key management routes. A key is a secret, so
// every route here needs a dashboard session, and only the create and the reveal
// answer a full value.
type Keys struct {
	DB    func() *repository.Store
	Quota *quota.Limits
	// Rates is every key's admission limits; the admission stage reads them.
	// Nil leaves the rate field out of every answer and refuses to set one.
	Rates *quota.Rates
	// Budget reads what a key spent against its budget. Nil leaves the meters out.
	Budget  *quota.Quota
	Codec   identity.Keys
	Machine identity.Machine
	Changed func()
	Log     redactor.Log
	// Users holds the standard-user accounts and their key assignments. Nil
	// leaves every caller the single operator.
	Users *auth.Users
	// Dir is DATA_DIR, where the machine id lives. The server creates it at
	// start-up, so this only reads it.
	Dir string
}

// keyView is one key as the list answers it: masked, never the value.
type keyView struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Key       string     `json:"key"`
	IsActive  bool       `json:"isActive"`
	CreatedAt string     `json:"createdAt"`
	Access    accessView `json:"access"`
	// ExpiresAt is when the key stops working; absent when it never does.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Expired is set once that time has passed.
	Expired bool `json:"expired,omitempty"`
	// Quota is the key's budget; absent when it has none.
	Quota *quota.Limit `json:"quota,omitempty"`
	// Rate is the key's admission limits; absent when it has none.
	Rate *quota.Rate `json:"rate,omitempty"`
	// Spend is what the key used in each budget window; absent when it has no
	// budget and when the read failed.
	Spend      map[string]spendView `json:"spend,omitempty"`
	Unreadable bool                 `json:"unreadable,omitempty"`
	MachineID  string               `json:"machineId,omitempty"`
	// ResponseCache is this key's switch for the answer cache.
	ResponseCache bool `json:"responseCache"`
	// Owner is the standard user the key belongs to; absent when nobody's.
	Owner string `json:"owner,omitempty"`
}

// accessView is the allow-list shape the dashboard sends and reads.
type accessView struct {
	Restricted bool     `json:"restricted"`
	Allow      []string `json:"allow"`
}

// spendView is one budget window's use, for the dashboard's meter.
type spendView struct {
	Requests int64   `json:"requests"`
	Tokens   int64   `json:"tokens"`
	Cost     float64 `json:"cost"`
}

// masked is the view of one stored key for a list or an update, with its budget
// when it has one, its answer-cache switch and its owner.
func masked(k repository.APIKey, budget *quota.Limit, cacheOn bool, owner string) keyView {
	allow := k.AccessAllow
	if allow == nil {
		allow = []string{}
	}
	return keyView{
		ID: k.ID, Name: k.Name, Key: auth.MaskKey(k.Key), IsActive: k.IsActive,
		CreatedAt: k.CreatedAt, Unreadable: k.Unreadable, Quota: budget, ResponseCache: cacheOn, Owner: owner,
		ExpiresAt: k.ExpiresAt, Expired: k.Expired(time.Now()),
		Access: accessView{Restricted: k.AccessRestricted, Allow: allow},
	}
}

// revealed is the view of one key with its full value, for the reveal only.
func revealed(k repository.APIKey, budget *quota.Limit, cacheOn bool, owner string) keyView {
	v := masked(k, budget, cacheOn, owner)
	if !k.Unreadable {
		v.Key = k.Key
	}
	return v
}

// cacheOn reports whether this key may use the answer cache. A read failure is
// off, the same as no row.
func cacheOn(ctx context.Context, st *repository.Store, id string) bool {
	on, err := st.KV().ResponseCacheEnabled(ctx, id)
	return err == nil && on
}

// limits returns every key's budget, or a failure the dashboard answers as a
// storage fault.
func (h *Keys) limits(c *gin.Context) (map[string]quota.Limit, bool) {
	if h.Quota == nil {
		storageDown(c)
		return nil, false
	}
	all, err := h.Quota.All(c.Request.Context())
	if err != nil {
		storageDown(c)
		return nil, false
	}
	return all, true
}

// sentence is a validator's lower-case message as the sentence the page shows.
func sentence(err error) string {
	msg := err.Error()
	return strings.ToUpper(msg[:1]) + msg[1:]
}

// rateTable returns every key's admission limits, or answers a storage fault. A
// failed read must not read as no limits: the page would show empty boxes, and
// saving the key would then delete the limits it never showed.
func (h *Keys) rateTable(c *gin.Context) (map[string]quota.Rate, bool) {
	if h.Rates == nil {
		return nil, true
	}
	all, err := h.Rates.All(c.Request.Context())
	if err != nil {
		storageDown(c)
		return nil, false
	}
	return all, true
}

// rateOf is one key's admission limits, or nil when it has none.
func rateOf(all map[string]quota.Rate, id string) *quota.Rate {
	if r, ok := all[id]; ok {
		return &r
	}
	return nil
}

// budgetOf is one key's budget, or nil when it has none.
func budgetOf(all map[string]quota.Limit, id string) *quota.Limit {
	if l, ok := all[id]; ok {
		return &l
	}
	return nil
}

func (h *Keys) store() *repository.Store { return storeOf(h.DB) }

// owned is the set of keys a standard user may touch. A nil set means every key,
// which is the admin and every caller the guard did not mark. A user with no
// user list owns nothing, so every key reads as someone else's.
func (h *Keys) owned(c *gin.Context) (map[string]bool, bool) {
	who, ok := server.SessionFrom(c)
	var session *auth.Session
	if ok {
		session = &who
	}
	var lister server.KeyLister
	if h.Users != nil {
		lister = h.Users
	}
	keys, scoped, err := server.ScopedKeys(c.Request.Context(), session, lister)
	if err != nil {
		storageDown(c)
		return nil, false
	}
	if !scoped {
		return nil, true
	}
	set := make(map[string]bool, len(keys))
	for _, id := range keys {
		set[id] = true
	}
	return set, true
}

// ownerMap is every key assignment. A read failure is an error, not an empty
// map: the dashboard sends the owner back on a save, so an empty map would
// unassign a key it merely failed to read.
func (h *Keys) ownerMap(rc context.Context) (map[string]string, error) {
	if h.Users == nil {
		return nil, nil
	}
	return h.Users.Owners(rc)
}

// fillSpend adds each budgeted key's use. A failed read leaves that key's meter
// out rather than failing the list; the budget itself is still enforced.
func (h *Keys) fillSpend(rc context.Context, keys []keyView) {
	if h.Budget == nil {
		return
	}
	for i := range keys {
		if keys[i].Quota == nil {
			continue
		}
		used, err := h.Budget.Used(rc, keys[i].ID)
		if err != nil {
			if h.Log != nil {
				h.Log.Warnf("keys: reading a budget's use failed: id=%s", keys[i].ID)
			}
			continue
		}
		spend := make(map[string]spendView, len(used))
		for window, t := range used {
			spend[window] = spendView{Requests: t.Requests, Tokens: t.Tokens, Cost: t.Cost}
		}
		keys[i].Spend = spend
	}
}

// List answers GET /api/keys: every key, oldest first, masked.
func (h *Keys) List(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	set, ok := h.owned(c)
	if !ok {
		return
	}
	rows, err := st.APIKeys().List(rc)
	if err != nil {
		storageDown(c)
		return
	}
	all, ok := h.limits(c)
	if !ok {
		return
	}
	cached, err := st.KV().ResponseCacheKeys(rc)
	if err != nil {
		// A switch that cannot be read is off, as a single key's is.
		cached = nil
	}
	owners, err := h.ownerMap(rc)
	if err != nil {
		storageDown(c)
		return
	}
	rates, ok := h.rateTable(c)
	if !ok {
		return
	}
	out := make([]keyView, 0, len(rows))
	for _, k := range rows {
		if set != nil && !set[k.ID] {
			continue
		}
		v := masked(k, budgetOf(all, k.ID), cached[k.ID], owners[k.ID])
		v.Rate = rateOf(rates, k.ID)
		out = append(out, v)
	}
	h.fillSpend(rc, out)
	c.JSON(http.StatusOK, gin.H{"keys": out})
}

// Show answers GET /api/keys/{id}: one key, masked like the list. A GET is a
// plain navigation the browser sends with its cookie, so it never carries the
// value; Reveal does.
func (h *Keys) Show(c *gin.Context) {
	h.view(c, false)
}

// Reveal answers POST /api/keys/{id}/reveal: the one answer besides create that
// carries a key's full value. It is a write-class call, so the same-origin gate
// covers it, and it is logged with the key's id, never the value.
func (h *Keys) Reveal(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	h.view(c, true)
}

func (h *Keys) view(c *gin.Context, full bool) {
	set, ok := h.owned(c)
	if !ok {
		return
	}
	k, ok := h.one(c)
	if !ok {
		return
	}
	if set != nil && !set[k.ID] {
		flat(c, http.StatusNotFound, "Key not found")
		return
	}
	rc := c.Request.Context()
	if full {
		if h.Log != nil {
			h.Log.Infof("keys: a key was revealed: id=%s key=%s", k.ID, auth.MaskKey(k.Key))
		}
		if k.Unreadable {
			flat(c, http.StatusInternalServerError, "This key's stored value cannot be read")
			return
		}
	}
	all, ok := h.limits(c)
	if !ok {
		return
	}
	owners, err := h.ownerMap(rc)
	if err != nil {
		storageDown(c)
		return
	}
	build := masked
	if full {
		build = revealed
	}
	rates, ok := h.rateTable(c)
	if !ok {
		return
	}
	one := []keyView{build(k, budgetOf(all, k.ID), cacheOn(rc, h.store(), k.ID), owners[k.ID])}
	one[0].Rate = rateOf(rates, k.ID)
	h.fillSpend(rc, one)
	c.JSON(http.StatusOK, gin.H{"key": one[0]})
}

// Create answers POST /api/keys: a fresh key for this machine, answered once.
func (h *Keys) Create(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		Name      string `json:"name"`
		Owner     string `json:"owner"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, keyRules, nil) {
		return
	}
	name := strings.TrimSpace(b.Name)
	if !auth.ValidName(name) {
		flat(c, http.StatusBadRequest, "The name must be 1 to 64 bytes with no control character")
		return
	}
	expiry, err := storedExpiry(b.ExpiresAt, time.Now())
	if err != nil {
		flat(c, http.StatusBadRequest, sentence(err))
		return
	}
	owner := strings.TrimSpace(b.Owner)
	rc := c.Request.Context()
	if owner != "" {
		if h.Users == nil {
			flat(c, http.StatusBadRequest, "That owner does not exist")
			return
		}
		if _, ok := h.Users.Get(rc, owner); !ok {
			flat(c, http.StatusBadRequest, "That owner does not exist")
			return
		}
	}
	machineID, found := h.Machine.Load(h.Dir)
	if !found {
		flat(c, http.StatusServiceUnavailable, "The machine id is not available yet")
		return
	}
	key, err := h.Codec.New(machineID)
	if err != nil {
		flat(c, http.StatusInternalServerError, "The key could not be generated")
		return
	}
	row, err := st.APIKeys().Create(rc, name, machineID, key)
	if err != nil {
		flat(c, http.StatusInternalServerError, "The key could not be stored")
		return
	}
	if owner != "" {
		if err := h.Users.SetOwner(rc, row.ID, owner); err != nil {
			// A key nobody can see is a key nobody can revoke.
			if _, derr := st.APIKeys().Delete(rc, row.ID); derr != nil && h.Log != nil {
				h.Log.Warnf("keys: a key left without an owner could not be removed: id=%s: %v", row.ID, derr)
			}
			ownerRefused(c, err)
			return
		}
	}
	if expiry != "" {
		if _, err := st.APIKeys().Update(rc, row.ID, repository.APIKeyPatch{ExpiresAt: &expiry}); err != nil {
			// A key must never be live without the expiry that was asked for.
			if _, derr := st.APIKeys().Delete(rc, row.ID); derr != nil && h.Log != nil {
				h.Log.Warnf("keys: a key left without its expiry could not be removed: id=%s: %v", row.ID, derr)
			}
			flat(c, http.StatusInternalServerError, "The key's expiry could not be stored")
			return
		}
	}
	h.changed()
	c.JSON(http.StatusCreated, gin.H{
		"id": row.ID, "key": key, "name": row.Name, "machineId": machineID,
	})
}

// Update answers PUT /api/keys/{id}: rename, enable or disable, and set the
// allow-list. Every field is optional; an unknown one is refused.
func (h *Keys) Update(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	id := c.Param("id")
	var b struct {
		Name          *string          `json:"name"`
		IsActive      *bool            `json:"isActive"`
		Access        codec.RawMessage `json:"access"`
		Quota         codec.RawMessage `json:"quota"`
		Rate          codec.RawMessage `json:"rate"`
		ResponseCache *bool            `json:"responseCache"`
		Owner         *string          `json:"owner"`
		ExpiresAt     codec.RawMessage `json:"expiresAt"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	shape := b
	shape.Access, shape.Quota, shape.Rate, shape.ExpiresAt = nil, nil, nil, nil
	if !server.Check(c, &shape, keyRules, nil) {
		return
	}
	set, ok := h.owned(c)
	if !ok {
		return
	}
	if set != nil {
		if !set[id] {
			flat(c, http.StatusNotFound, "Key not found")
			return
		}
		// A standard user renames their key and nothing else: pausing it, its
		// budget, allow-list, cache switch and owner belong to the admin.
		if b.IsActive != nil || len(b.Access) > 0 || len(b.Quota) > 0 || len(b.Rate) > 0 || len(b.ExpiresAt) > 0 || b.ResponseCache != nil || b.Owner != nil || b.Name == nil {
			flat(c, http.StatusForbidden, "A standard user may only rename a key")
			return
		}
	}
	patch, budget, ok := h.checkedUpdate(c, b)
	if !ok {
		return
	}
	rate, ok := h.checkedRate(c, b.Rate)
	if !ok {
		return
	}
	if b.ResponseCache != nil && *b.ResponseCache {
		doc, err := st.Settings().Effective(c.Request.Context())
		if err != nil {
			storageDown(c)
			return
		}
		if !responseCacheOn(doc) {
			flat(c, http.StatusConflict, "Turn on the response cache in Settings first")
			return
		}
	}
	row, err := st.APIKeys().Update(c.Request.Context(), id, patch)
	if errors.Is(err, repository.ErrNotFound) {
		flat(c, http.StatusNotFound, "Key not found")
		return
	}
	if err != nil {
		flat(c, http.StatusInternalServerError, "The key could not be updated")
		return
	}
	rc := c.Request.Context()
	if budget != nil {
		if err := h.storeBudget(rc, id, *budget); err != nil {
			flat(c, http.StatusInternalServerError, "The key's budget could not be stored")
			return
		}
	}
	if rate != nil {
		if err := h.storeRate(rc, id, *rate); err != nil {
			flat(c, http.StatusInternalServerError, "The key's rate limits could not be stored")
			return
		}
	}
	if b.ResponseCache != nil {
		if err := setCacheSwitch(rc, st, id, *b.ResponseCache); err != nil {
			flat(c, http.StatusInternalServerError, "The key's cache switch could not be stored")
			return
		}
	}
	if b.Owner != nil {
		if err := h.Users.SetOwner(rc, id, strings.TrimSpace(*b.Owner)); err != nil {
			ownerRefused(c, err)
			return
		}
	}
	h.changed()
	all, ok := h.limits(c)
	if !ok {
		return
	}
	owners, err := h.ownerMap(rc)
	if err != nil {
		storageDown(c)
		return
	}
	rates, ok := h.rateTable(c)
	if !ok {
		return
	}
	v := masked(row, budgetOf(all, row.ID), cacheOn(rc, st, row.ID), owners[row.ID])
	v.Rate = rateOf(rates, row.ID)
	c.JSON(http.StatusOK, gin.H{"key": v})
}

// checkedRate validates the rate field before anything is stored. nil with ok
// means the request carries none.
func (h *Keys) checkedRate(c *gin.Context, raw codec.RawMessage) (*quota.Rate, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	rate, err := quota.ValidateRate(gjson.ParseBytes(raw))
	if err != nil {
		flat(c, http.StatusBadRequest, sentence(err))
		return nil, false
	}
	if h.Rates == nil {
		storageDown(c)
		return nil, false
	}
	return &rate, true
}

// storeRate stores a key's rate limits. An empty one is how a client clears them.
func (h *Keys) storeRate(ctx context.Context, id string, rate quota.Rate) error {
	if rate.Empty() {
		return h.Rates.Delete(ctx, id)
	}
	return h.Rates.Set(ctx, id, rate)
}

// ownerRefused turns an assignment the user list refuses into the answer the
// dashboard shows: a missing user is a bad request, anything else the store.
func ownerRefused(c *gin.Context, err error) {
	if errors.Is(err, auth.ErrUserMissing) || errors.Is(err, auth.ErrUserName) || errors.Is(err, auth.ErrUserEmail) {
		flat(c, http.StatusBadRequest, "That owner does not exist")
		return
	}
	storageDown(c)
}

// storeBudget stores a key's budget. An empty one is how a client clears it.
func (h *Keys) storeBudget(ctx context.Context, id string, budget quota.Limit) error {
	if budget.Empty() {
		return h.Quota.Clear(ctx, id)
	}
	return h.Quota.Set(ctx, id, budget)
}

// setCacheSwitch turns a key's answer cache on or off. The switch is a kv row,
// not a column: a 9router schema has nowhere to put it, and a key without the
// row is off.
func setCacheSwitch(ctx context.Context, st *repository.Store, id string, on bool) error {
	if on {
		return st.KV().Set(ctx, repository.ScopeResponseCache, id, `{"enabled":true}`)
	}
	return st.KV().Delete(ctx, repository.ScopeResponseCache, id)
}

// Delete answers DELETE /api/keys/{id}.
func (h *Keys) Delete(c *gin.Context) {
	// The guard already keeps a standard user off this route; the handler holds
	// the same line so a routing mistake cannot hand them a key's deletion.
	if who, ok := server.SessionFrom(c); ok && who.Role == auth.RoleUser {
		flat(c, http.StatusForbidden, "Only the administrator can delete a key")
		return
	}
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	deleted, err := st.APIKeys().Delete(c.Request.Context(), c.Param("id"))
	if err != nil {
		flat(c, http.StatusInternalServerError, "The key could not be deleted")
		return
	}
	if !deleted {
		flat(c, http.StatusNotFound, "Key not found")
		return
	}
	rc := c.Request.Context()
	if h.Users != nil {
		if err := h.Users.SetOwner(rc, c.Param("id"), ""); err != nil && h.Log != nil {
			h.Log.Warnf("keys: the owner of a deleted key could not be cleared: id=%s: %v", c.Param("id"), err)
		}
	}
	if h.Quota != nil {
		// A budget with no key is harmless; the row goes with it.
		if err := h.Quota.Delete(rc, c.Param("id")); err != nil && h.Log != nil {
			h.Log.Warnf("keys: the budget of a deleted key could not be removed: id=%s: %v", c.Param("id"), err)
		}
	}
	if h.Rates != nil {
		if err := h.Rates.Delete(rc, c.Param("id")); err != nil && h.Log != nil {
			h.Log.Warnf("keys: the rate limits of a deleted key could not be removed: id=%s: %v", c.Param("id"), err)
		}
	}
	if err := st.KV().Delete(rc, repository.ScopeResponseCache, c.Param("id")); err != nil && h.Log != nil {
		h.Log.Warnf("keys: the cache setting of a deleted key could not be removed: id=%s: %v", c.Param("id"), err)
	}
	h.changed()
	c.JSON(http.StatusOK, gin.H{"message": "Key deleted successfully"})
}

// one reads the key a route names.
func (h *Keys) one(c *gin.Context) (repository.APIKey, bool) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return repository.APIKey{}, false
	}
	k, found, err := st.APIKeys().GetByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		storageDown(c)
		return repository.APIKey{}, false
	}
	if !found {
		flat(c, http.StatusNotFound, "Key not found")
		return repository.APIKey{}, false
	}
	return k, true
}

// changed drops every cached key so a revocation or an edit takes effect at
// once rather than at the cache's own expiry.
func (h *Keys) changed() {
	if h.Quota != nil {
		h.Quota.Changed()
	}
	if h.Rates != nil {
		h.Rates.Changed()
	}
	if h.Changed != nil {
		h.Changed()
	}
}

// keyUpdate is the body of POST /api/keys/{id} (PATCH semantics).
type keyUpdate struct {
	Name          *string          `json:"name"`
	IsActive      *bool            `json:"isActive"`
	Access        codec.RawMessage `json:"access"`
	Quota         codec.RawMessage `json:"quota"`
	Rate          codec.RawMessage `json:"rate"`
	ResponseCache *bool            `json:"responseCache"`
	Owner         *string          `json:"owner"`
	ExpiresAt     codec.RawMessage `json:"expiresAt"`
}

// checkedUpdate validates every field before any is stored, so a refusal leaves
// the key as it was.
func (h *Keys) checkedUpdate(c *gin.Context, b keyUpdate) (repository.APIKeyPatch, *quota.Limit, bool) {
	patch := repository.APIKeyPatch{}
	if b.Name != nil {
		name := strings.TrimSpace(*b.Name)
		if !auth.ValidName(name) {
			flat(c, http.StatusBadRequest, "The name must be 1 to 64 bytes with no control character")
			return patch, nil, false
		}
		patch.Name = &name
	}
	patch.IsActive = b.IsActive
	if b.Owner != nil {
		if h.Users == nil {
			storageDown(c)
			return patch, nil, false
		}
		if owner := strings.TrimSpace(*b.Owner); owner != "" {
			if _, ok := h.Users.Get(c.Request.Context(), owner); !ok {
				flat(c, http.StatusBadRequest, "That owner does not exist")
				return patch, nil, false
			}
		}
	}
	if len(b.Access) > 0 && string(b.Access) != "null" {
		checked, err := auth.ValidateAccess(gjson.ParseBytes(b.Access))
		if err != nil {
			flat(c, http.StatusBadRequest, sentence(err))
			return patch, nil, false
		}
		patch.Access = &checked
	}
	if len(b.ExpiresAt) > 0 {
		raw := gjson.ParseBytes(b.ExpiresAt)
		if raw.Type != gjson.Null && raw.Type != gjson.String {
			flat(c, http.StatusBadRequest, "The expiry must be a string or null")
			return patch, nil, false
		}
		expiry, err := storedExpiry(raw.String(), time.Now())
		if err != nil {
			flat(c, http.StatusBadRequest, sentence(err))
			return patch, nil, false
		}
		patch.ExpiresAt = &expiry
	}
	var budget *quota.Limit
	if len(b.Quota) > 0 && string(b.Quota) != "null" {
		limit, err := quota.Validate(gjson.ParseBytes(b.Quota))
		if err != nil {
			flat(c, http.StatusBadRequest, sentence(err))
			return patch, nil, false
		}
		if h.Quota == nil {
			storageDown(c)
			return patch, nil, false
		}
		budget = &limit
	}
	return patch, budget, true
}
