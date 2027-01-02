package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

const (
	modelLockPrefix = "modelLock_"
	accountLockKey  = "modelLock___all"
	maxReasonRunes  = 200

	// StatusActive is what `testStatus` holds for a working account.
	StatusActive = "active"

	// StatusExpired is what the `testStatus` field of a connection's data holds
	// when its refresh token was refused for good. Account selection skips it
	// until it is reconnected.
	StatusExpired = "expired"
)

// connectionFields are the data keys a new connection may carry; anything
// else a caller sends is dropped.
var connectionFields = []string{
	"displayName", "globalPriority", "defaultModel", "accessToken", "refreshToken", "expiresAt", "tokenType",
	"scope", "projectId", "apiKey", "testStatus", "lastTested", "lastError", "lastErrorAt", "rateLimitedUntil",
	"expiresIn", "errorCode", "consecutiveUseCount", "idToken", "lastRefreshAt",
}

// Connection is a provider account. Data holds every field that has no column.
type Connection struct {
	ID        string
	Provider  string
	AuthType  string
	Name      string
	Email     string
	Priority  int64
	IsActive  bool
	Data      string
	CreatedAt string
	UpdatedAt string
	// Corrupt marks a row whose data column is not a valid JSON object or whose
	// sealed fields do not open; such a row is returned as stored and never
	// written.
	Corrupt bool
	// stored is the data column as read, with the secrets still sealed.
	stored string
}

// Doc returns the data column for reading single fields.
func (c Connection) Doc() document.Doc { return document.From(c.Data) }

// RateLimited reports a connection whose last failure was a 429, the one code a
// usage reading can show is gone.
func (c Connection) RateLimited() bool { return rateLimitedData(c.Doc()) }

func rateLimitedData(d document.Doc) bool {
	code, _ := d.GetInt("errorCode")
	return code == rateLimited
}

// ConnInput describes a connection to create. Fields and PSD hold raw JSON values.
type ConnInput struct {
	Provider string
	AuthType string
	Name     string
	Email    string
	IsActive *bool
	// Priority asks for a place in the provider's list; zero or less appends.
	Priority int64
	Fields   map[string]string
	PSD      string
}

// ConnFilter narrows a connection listing.
type ConnFilter struct {
	Provider string
	IsActive *bool
}

// ConnPatch is a partial update; nil and empty fields are left alone.
type ConnPatch struct {
	Name     *string
	Email    *string
	IsActive *bool
	Priority *int64
	Fields   map[string]string
	// PSD is merged key by key over the row's provider specific data, so a
	// reconnect keeps what the old login stored and changes only what the new one
	// knows.
	PSD string
}

// ConnectionsRepo reads and writes the providerConnections table.
type ConnectionsRepo struct{ s *Store }

// Connections returns the connection repository.
func (s *Store) Connections() *ConnectionsRepo { return &ConnectionsRepo{s} }

const connCols = `"id","provider","authType","name","email","priority","isActive","data","createdAt","updatedAt"`

type connRow struct {
	ID        string         `db:"id"`
	Provider  string         `db:"provider"`
	AuthType  string         `db:"authType"`
	Name      sql.NullString `db:"name"`
	Email     sql.NullString `db:"email"`
	Priority  sql.NullInt64  `db:"priority"`
	IsActive  sql.NullInt64  `db:"isActive"`
	Data      string         `db:"data"`
	CreatedAt string         `db:"createdAt"`
	UpdatedAt string         `db:"updatedAt"`
}

func (s *Store) connFromRow(r connRow) Connection {
	c := Connection{
		ID: r.ID, Provider: r.Provider, AuthType: r.AuthType, Name: nullStr(r.Name), Email: nullStr(r.Email),
		Priority: r.Priority.Int64, IsActive: r.IsActive.Valid && r.IsActive.Int64 == 1,
		Data: r.Data, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, stored: r.Data,
	}
	plain, opened := s.OpenConnectionData(c.ID, c.Data)
	if !opened {
		c.Corrupt = true
		return c
	}
	c.Data = plain
	_, err := document.ParseDoc(c.Data)
	c.Corrupt = err != nil
	return c
}

func sortPriority(p int64) int64 {
	if p == 0 {
		return 999
	}
	return p
}

func (r *ConnectionsRepo) rows(x sqldb.Conn, where string, args ...any) ([]Connection, error) {
	var rows []connRow
	if err := r.s.sel(x, &rows, `SELECT `+connCols+` FROM "providerConnections"`+where, args...); err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(rows))
	for _, row := range rows {
		out = append(out, r.s.connFromRow(row))
	}
	return out, nil
}

// List returns connections ordered by priority; unset priorities sort last.
// The active list is served from the store's cached snapshot, filtered in
// memory. Every other filter reads the database.
func (r *ConnectionsRepo) List(ctx context.Context, f ConnFilter) ([]Connection, error) {
	if f.IsActive != nil && *f.IsActive {
		all, err := r.s.activeConns(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]Connection, 0, len(all))
		for _, c := range all {
			if f.Provider == "" || c.Provider == f.Provider {
				out = append(out, c)
			}
		}
		return out, nil
	}
	var conds []string
	var args []any
	if f.Provider != "" {
		conds, args = append(conds, `"provider" = ?`), append(args, dialect.StripNUL(f.Provider))
	}
	if f.IsActive != nil {
		conds, args = append(conds, `"isActive" = ?`), append(args, dialect.BoolInt(*f.IsActive))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	list, err := r.rows(r.s.on(ctx), where, args...)
	if err != nil {
		return nil, err
	}
	sortByPriority(list)
	return list, nil
}

// sortByPriority orders connections the way every reader expects.
func sortByPriority(list []Connection) {
	sort.SliceStable(list, func(i, j int) bool { return sortPriority(list[i].Priority) < sortPriority(list[j].Priority) })
}

// Get finds a connection by id. An active row is served from the cached
// snapshot; an inactive one falls back to the database.
func (r *ConnectionsRepo) Get(ctx context.Context, id string) (Connection, bool, error) {
	all, err := r.s.activeConns(ctx)
	if err != nil {
		return Connection{}, false, err
	}
	for _, c := range all {
		if c.ID == id {
			return c, true, nil
		}
	}
	list, err := r.rows(r.s.on(ctx), ` WHERE "id" = ?`, dialect.StripNUL(id))
	if err != nil || len(list) == 0 {
		return Connection{}, false, err
	}
	return list[0], true, nil
}

// lockRow reads a row inside tx for a write. A corrupt row is refused.
func (r *ConnectionsRepo) lockRow(tx sqldb.Conn, id string) (Connection, document.Doc, error) {
	list, err := r.rows(tx, ` WHERE "id" = ?`, dialect.StripNUL(id))
	if err != nil {
		return Connection{}, document.Doc{}, err
	}
	if len(list) == 0 {
		return Connection{}, document.Doc{}, ErrNotFound
	}
	if list[0].Corrupt {
		return list[0], document.From(list[0].Data), fmt.Errorf("connection %s: %w", id, document.ErrCorruptRow)
	}
	d, err := document.ParseDoc(list[0].Data)
	if err != nil {
		return list[0], d, fmt.Errorf("connection %s: %w", id, document.ErrCorruptRow)
	}
	return list[0], d, nil
}

func (r *ConnectionsRepo) writeData(tx sqldb.Conn, c Connection, d document.Doc) (Connection, error) {
	box, err := r.s.sealer()
	if err != nil {
		return c, err
	}
	c.Data, c.UpdatedAt = d.String(), dialect.Now()
	sealed, err := sealFields(box, dialect.StripNUL(c.Data), c.stored, connSecretPaths, connAAD(c.ID))
	if err != nil {
		return c, err
	}
	err = r.s.stmt(tx, `UPDATE "providerConnections" SET "name"=?,"email"=?,"priority"=?,"isActive"=?,"data"=?,"updatedAt"=? WHERE "id"=?`,
		dialect.NullText(c.Name), dialect.NullText(c.Email), nullInt(c.Priority), dialect.BoolInt(c.IsActive), sealed, c.UpdatedAt, c.ID)
	c.stored = sealed
	return c, err
}

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// applyFields sets raw JSON values; activating an account (testStatus
// "active") also clears its error state and every model lock.
func applyFields(d *document.Doc, fields map[string]string) error {
	for _, k := range sortedKeys(fields) {
		if err := d.SetRaw(k, fields[k]); err != nil {
			return err
		}
	}
	status, ok := fields["testStatus"]
	if !ok || gjson.Parse(status).Type != gjson.String || gjson.Parse(status).String() != "active" {
		return nil
	}
	for _, k := range []string{"lastError", "lastErrorAt"} {
		if _, set := fields[k]; !set {
			if err := d.SetNull(k); err != nil {
				return err
			}
		}
	}
	for _, k := range []string{"errorCode", "rateLimitedUntil"} {
		if err := d.SetNull(k); err != nil {
			return err
		}
	}
	if err := d.SetInt("backoffLevel", 0); err != nil {
		return err
	}
	return clearAllLocks(d)
}

// mergePSD lays a provider specific data object over the row's own: a key the
// new data names is replaced, every other key stays. A stored value that is not
// an object starts again as one.
func mergePSD(d *document.Doc, raw string) error {
	next := gjson.Parse(raw)
	if !next.IsObject() {
		return nil
	}
	set := map[string]string{}
	next.ForEach(func(k, v gjson.Result) bool {
		set[k.String()] = v.Raw
		return true
	})
	merged, err := patchObject(*d, "providerSpecificData", set, nil)
	if err != nil {
		return err
	}
	return d.SetRaw("providerSpecificData", merged)
}

// Reconnect writes a fresh login onto an existing connection. The row must exist,
// belong to the provider and be an OAuth login: a login never overwrites another
// provider's account or puts a token on a key-based one. The email the login
// reports replaces the row's, so a later login for the old address cannot match
// this row; an empty one leaves it as it was.
func (r *ConnectionsRepo) Reconnect(ctx context.Context, id, provider, email string, fields map[string]string, psd string) error {
	c, found, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if !found || c.Provider != provider || c.AuthType != "oauth" {
		return ErrNotFound
	}
	patch := ConnPatch{Fields: fields, PSD: psd}
	if email != "" {
		patch.Email = &email
	}
	_, err = r.Update(ctx, id, patch)
	return err
}

func psdOf(c Connection) gjson.Result { return gjson.Get(c.Data, "providerSpecificData") }

// sameIdentity decides whether an OAuth login belongs to an existing row with the same email.
func sameIdentity(provider string, incoming gjson.Result, existing Connection) bool {
	if inGH := incoming.Get("githubUserId").String(); inGH != "" {
		return inGH == psdOf(existing).Get("githubUserId").String()
	}
	inWs, exWs := incoming.Get("chatgptAccountId").String(), psdOf(existing).Get("chatgptAccountId").String()
	if provider == "codex" {
		return inWs != "" && exWs != "" && inWs == exWs
	}
	if inWs != "" && exWs != "" {
		return inWs == exWs
	}
	if inWs != "" || exWs != "" {
		return false
	}
	inUser, exUser := incoming.Get("username").String(), psdOf(existing).Get("username").String()
	if inUser != "" && exUser != "" {
		return inUser == exUser
	}
	return inUser == "" && exUser == ""
}

func connectionName(in ConnInput, psd gjson.Result, poolSize int64) string {
	if in.Name != "" {
		return in.Name
	}
	if in.AuthType != "oauth" && in.AuthType != "access_token" {
		return ""
	}
	fallback := in.Email
	if fallback == "" {
		fallback = "Account " + strconv.FormatInt(poolSize+1, 10)
	}
	if in.Provider == "github" {
		for _, v := range []string{psd.Get("githubLogin").String(), psd.Get("githubEmail").String(), in.Email, psd.Get("githubName").String()} {
			if v != "" {
				return v
			}
		}
	}
	return fallback
}

// applyCreate sets the supplied fields, and the provider data when it has keys.
func applyCreate(d *document.Doc, fields map[string]string, psd gjson.Result) error {
	if err := applyFields(d, fields); err != nil {
		return err
	}
	if psd.IsObject() && len(psd.Map()) > 0 {
		return d.SetRaw("providerSpecificData", psd.Raw)
	}
	return nil
}

type poolStats struct {
	Size    int64 `db:"size"`
	MaxPrio int64 `db:"maxPrio"`
}

// Create adds a connection, or updates the one it duplicates: an OAuth login
// with the same identity, or an API key with the same provider and name.
// allowOverwrite false turns the API-key case into an ErrNameConflict.
func (r *ConnectionsRepo) Create(ctx context.Context, in ConnInput, allowOverwrite *bool) (Connection, error) {
	if _, err := r.s.sealer(); err != nil {
		return Connection{}, err
	}
	if in.AuthType == "" {
		in.AuthType = "oauth"
	}
	psd, fields, err := prepareCreate(in)
	if err != nil {
		return Connection{}, err
	}
	var out Connection
	err = r.s.Tx(ctx, func(tx sqldb.Conn) error {
		var candidates []Connection
		var err error
		switch {
		case in.AuthType == "oauth" && psd.Get("githubUserId").String() != "":
			// A GitHub profile often hides its email, so the account is known by
			// its user id.
			candidates, err = r.rows(tx, ` WHERE "provider" = ? AND "authType" = 'oauth' ORDER BY "createdAt","id"`, dialect.StripNUL(in.Provider))
		case in.AuthType == "oauth" && in.Email != "":
			candidates, err = r.rows(tx, ` WHERE "provider" = ? AND "authType" = 'oauth' AND "email" = ? ORDER BY "createdAt","id"`, dialect.StripNUL(in.Provider), dialect.StripNUL(in.Email))
		case in.AuthType == "apikey" && in.Name != "":
			candidates, err = r.rows(tx, ` WHERE "provider" = ? AND "authType" = 'apikey' AND "name" = ? ORDER BY "createdAt","id"`, dialect.StripNUL(in.Provider), dialect.StripNUL(in.Name))
		}
		if err != nil {
			return err
		}
		for _, c := range candidates {
			if c.Corrupt || (in.AuthType == "oauth" && !sameIdentity(in.Provider, psd, c)) {
				continue
			}
			if in.AuthType == "apikey" && allowOverwrite != nil && !*allowOverwrite {
				return &ErrNameConflict{ExistingID: c.ID, ExistingName: c.Name}
			}
			d, _ := document.ParseDoc(c.Data)
			if err := applyCreate(&d, fields, psd); err != nil {
				return err
			}
			if in.IsActive != nil {
				c.IsActive = *in.IsActive
			}
			out, err = r.writeData(tx, c, d)
			return err
		}

		out, err = r.insertNew(tx, in, psd, fields)
		return err
	})
	return out, err
}

// prepareCreate checks the parts of a create that need no transaction: the
// providerSpecificData object and the stored fields.
func prepareCreate(in ConnInput) (psd gjson.Result, fields map[string]string, err error) {
	if in.PSD != "" {
		if !gjson.Valid(in.PSD) || !gjson.Parse(in.PSD).IsObject() {
			return psd, nil, errors.New("repository: providerSpecificData is not a JSON object")
		}
		psd = gjson.Parse(in.PSD)
	}
	fields = map[string]string{}
	for _, f := range connectionFields {
		if v, ok := in.Fields[f]; ok && v != "null" {
			fields[f] = v
		}
	}
	for _, v := range fields {
		if !gjson.Valid(v) {
			return psd, nil, errors.New("repository: connection field is not valid JSON")
		}
	}
	return psd, fields, nil
}

// insertNew writes a connection no existing row matched, at the end of its
// provider's priority order.
func (r *ConnectionsRepo) insertNew(tx sqldb.Conn, in ConnInput, psd gjson.Result, fields map[string]string) (out Connection, err error) {
	var stats []poolStats
	if err := r.s.sel(tx, &stats, `SELECT COUNT(*) AS size, COALESCE(MAX("priority"),0) AS "maxPrio" FROM "providerConnections" WHERE "provider" = ?`, dialect.StripNUL(in.Provider)); err != nil {
		return out, err
	}
	if len(stats) != 1 {
		return out, fmt.Errorf("repository: pool statistics returned %d rows", len(stats))
	}
	d, _ := document.ParseDoc("{}")
	if err := applyCreate(&d, fields, psd); err != nil {
		return out, err
	}
	ts := dialect.Now()
	out = Connection{
		ID: dialect.NewID(), Provider: dialect.StripNUL(in.Provider), AuthType: dialect.StripNUL(in.AuthType),
		Name: connectionName(in, psd, stats[0].Size), Email: in.Email, Priority: stats[0].MaxPrio + 1, IsActive: in.IsActive == nil || *in.IsActive,
		Data: d.String(), CreatedAt: ts, UpdatedAt: ts,
	}
	sealed, err := r.s.SealConnectionData(out.ID, dialect.StripNUL(out.Data))
	if err != nil {
		return out, err
	}
	out.stored = sealed
	err = r.s.stmt(tx, `INSERT INTO "providerConnections"(`+connCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		out.ID, out.Provider, out.AuthType, dialect.NullText(out.Name), dialect.NullText(out.Email), out.Priority, dialect.BoolInt(out.IsActive), sealed, ts, ts)
	if err != nil || in.Priority < 1 {
		return out, err
	}
	out.Priority, err = r.place(tx, out.Provider, out.ID, in.Priority)
	return out, err
}

// Update merges a patch into a connection, touching only the patched keys of its data.
func (r *ConnectionsRepo) Update(ctx context.Context, id string, p ConnPatch) (Connection, error) {
	var out Connection
	err := r.s.Tx(ctx, func(tx sqldb.Conn) error {
		c, d, err := r.lockRow(tx, id)
		if err != nil {
			return err
		}
		if err := applyFields(&d, p.Fields); err != nil {
			return err
		}
		if p.Name != nil {
			c.Name = *p.Name
		}
		if p.Email != nil {
			c.Email = *p.Email
		}
		if p.IsActive != nil {
			c.IsActive = *p.IsActive
		}
		if p.Priority != nil {
			c.Priority = *p.Priority
		}
		if p.PSD != "" {
			if err := mergePSD(&d, p.PSD); err != nil {
				return err
			}
		}
		if out, err = r.writeData(tx, c, d); err != nil {
			return err
		}
		if p.Priority != nil {
			out.Priority, err = r.place(tx, c.Provider, c.ID, *p.Priority)
		}
		return err
	})
	return out, err
}

// reorder renumbers a provider's priorities to 1..N. An unranked row sorts
// last, as in every list; ties go to the most recently updated row.
func (r *ConnectionsRepo) reorder(tx sqldb.Conn, provider string) error {
	_, err := r.place(tx, provider, "", 0)
	return err
}

// place renumbers a provider's list to 1..N, first putting the row id at rank
// (a rank past the end is the end). It returns the rank the row took, or 0 when
// id is empty.
func (r *ConnectionsRepo) place(tx sqldb.Conn, provider, id string, rank int64) (int64, error) {
	list, err := r.rows(tx, ` WHERE "provider" = ?`, provider)
	if err != nil {
		return 0, err
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if pa, pb := sortPriority(a.Priority), sortPriority(b.Priority); pa != pb {
			return pa < pb
		}
		if c := dialect.CompareTimestamps(a.UpdatedAt, b.UpdatedAt); c != 0 {
			return c > 0
		}
		if c := dialect.CompareTimestamps(a.CreatedAt, b.CreatedAt); c != 0 {
			return c < 0
		}
		return a.ID < b.ID
	})
	var took int64
	if at := slices.IndexFunc(list, func(c Connection) bool { return c.ID == id }); at >= 0 {
		row := list[at]
		list = slices.Delete(list, at, at+1)
		to := min(max(rank, 1)-1, int64(len(list)))
		list = slices.Insert(list, int(to), row)
		took = to + 1
	}
	for i, c := range list {
		if want := int64(i + 1); c.Priority != want {
			if err := r.s.stmt(tx, `UPDATE "providerConnections" SET "priority" = ? WHERE "id" = ?`, want, c.ID); err != nil {
				return 0, err
			}
		}
	}
	return took, nil
}

// Delete removes a connection and closes the gap in its provider's priorities.
func (r *ConnectionsRepo) Delete(ctx context.Context, id string) (bool, error) {
	found := false
	err := r.s.Tx(ctx, func(tx sqldb.Conn) error {
		var provider []string
		if err := r.s.sel(tx, &provider, `SELECT "provider" FROM "providerConnections" WHERE "id" = ?`, dialect.StripNUL(id)); err != nil {
			return err
		}
		if len(provider) == 0 {
			return nil
		}
		if err := r.s.stmt(tx, `DELETE FROM "providerConnections" WHERE "id" = ?`, dialect.StripNUL(id)); err != nil {
			return err
		}
		found = true
		return r.reorder(tx, provider[0])
	})
	return found, err
}

// Count returns the number of connections of every provider, active or not.
func (r *ConnectionsRepo) Count(ctx context.Context) (int64, error) {
	return r.s.count(r.s.on(ctx), `SELECT COUNT(*) FROM "providerConnections"`)
}
