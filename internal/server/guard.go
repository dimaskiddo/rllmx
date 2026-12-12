package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
)

type callerKey struct{}

// CallerFrom returns who a client API request acts as; the guard sets it on
// every client API route it lets through.
func CallerFrom(c *gin.Context) (identity.Caller, bool) {
	caller, ok := c.Request.Context().Value(callerKey{}).(identity.Caller)
	return caller, ok
}

// WithCaller records who a request acts as. The guard calls it for every client
// API route; a test calls it to stand in for the guard.
func WithCaller(c *gin.Context, caller identity.Caller) {
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), callerKey{}, caller))
}

type settleKey struct{}

// SettleFrom returns the function that settles the admission a request holds,
// and false when none is held. The handler calls it with the tokens the answer
// used; the admission stage runs it again with the status when the handler
// never did.
func SettleFrom(c *gin.Context) (func(tokens int64), bool) {
	f, ok := c.Request.Context().Value(settleKey{}).(func(int64))
	return f, ok
}

// WithSettle records how a request settles its admission.
func WithSettle(c *gin.Context, settle func(tokens int64)) {
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), settleKey{}, settle))
}

// Guard decides who may reach which route. Every route is declared through
// Handle, which records its class; Protect, installed after the recovery and
// request-id stages, reads the class and the socket peer, never a forwarded client IP.
// Routes are declared before serving starts, so the table needs no lock.
type Guard struct {
	auth          Authenticator
	trustLoopback bool
	routes        map[string]Class
	shapes        []routeShape
}

// routeShape is a declared route with its pattern split once, so a miss is
// matched without walking the engine's tree or splitting a pattern again.
type routeShape struct {
	method string
	class  Class
	segs   []string
}

// NewGuard builds a guard. A nil authenticator denies everything.
func NewGuard(auth Authenticator, trustLoopback bool) *Guard {
	if auth == nil {
		auth = denyAll{}
	}
	return &Guard{auth: auth, trustLoopback: trustLoopback, routes: map[string]Class{}}
}

// Handle registers a route on engine and records its class. A {name} segment is
// gin's :name. It panics on a mistake that would leave a route unguarded or
// wrongly guarded, because that is a bug in the program, not a runtime
// condition.
func (g *Guard) Handle(engine *gin.Engine, class Class, method, path string, handler gin.HandlerFunc) {
	if !class.valid() {
		panic(fmt.Sprintf("http: route %s %s has an unknown guard class", method, path))
	}
	switch {
	case IsClientAPI(path) && class != ClassLLM:
		panic(fmt.Sprintf("http: client API route %s %s must be ClassLLM", method, path))
	case !IsClientAPI(path) && class == ClassLLM:
		panic(fmt.Sprintf("http: ClassLLM is for /v1 and /v1beta only, not %s %s", method, path))
	case IsDashboardAPI(path) && class == ClassPage:
		panic(fmt.Sprintf("http: %s %s is an API route, not a page", method, path))
	}
	route := ginPath(path)
	methods := []string{method}
	if method == http.MethodGet {
		// gin registers one method per route; the driver this replaced added
		// HEAD beside every GET.
		methods = append(methods, http.MethodHead)
	}
	for _, m := range methods {
		if _, dup := g.routes[m+" "+route]; dup {
			panic("http: route registered twice: " + m + " " + route)
		}
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodHead:
		engine.Handle(method, route, handler)
		if method == http.MethodGet {
			engine.Handle(http.MethodHead, route, handler)
		}
	default:
		panic(fmt.Sprintf("http: route %s %s has an unsupported method", method, path))
	}
	segs := strings.Split(route, "/")
	for _, m := range methods {
		g.routes[m+" "+route] = class
		g.shapes = append(g.shapes, routeShape{method: m, class: class, segs: segs})
	}
}

// ginPath turns the declared {name} segment into gin's :name.
func ginPath(path string) string {
	if !strings.Contains(path, "{") {
		return path
	}
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			segs[i] = ":" + strings.TrimSuffix(name, "}")
		}
	}
	return strings.Join(segs, "/")
}

// RouteClass returns the class a route was registered with.
func (g *Guard) RouteClass(method, path string) (Class, bool) {
	c, ok := g.routes[method+" "+ginPath(path)]
	return c, ok
}

// Unclassified lists the routes in infos that were not declared through
// Handle, so the start can refuse a route added on the bare engine.
func (g *Guard) Unclassified(infos gin.RoutesInfo) []string {
	var missing []string
	for _, info := range infos {
		if _, ok := g.routes[info.Method+" "+info.Path]; !ok {
			missing = append(missing, info.Method+" "+info.Path)
		}
	}
	sort.Strings(missing)
	return slices.Compact(missing)
}

func (g *Guard) classOf(c *gin.Context) (Class, bool) {
	fp := c.FullPath()
	if fp == "" {
		return 0, false
	}
	class, ok := g.routes[c.Request.Method+" "+fp]
	return class, ok
}

// deny answers in the client's format and stops the chain.
func deny(c *gin.Context, status int, msg string) {
	failure.WriteFor(c.Writer, c.Request, status, msg)
	c.AbortWithStatus(status)
}

// Protect is the guard middleware body. It runs for every request, matched or
// not, so a mistyped or hidden path is answered the same way as a real one.
func (g *Guard) Protect(c *gin.Context) {
	r := c.Request
	class, routed := g.classOf(c)
	if !routed {
		class = g.unrouted(r.URL.Path)
	}
	local := isLocalRequest(r, g.trustLoopback)
	who, signedIn := g.auth.SessionInfo(r)
	anonymousOK := local && !g.auth.RequireLogin(r.Context())
	keyOK, keyExpired := false, false
	var caller identity.Caller
	if class == ClassLLM {
		limiter, throttled := g.auth.(keyLimiter)
		throttled = throttled && !local
		if throttled && identity.ExtractKey(r) != "" {
			if wait := limiter.KeyLocked(r); wait > 0 {
				c.Header("Retry-After", strconv.FormatInt(failure.RetryAfterSeconds(wait), 10))
				deny(c, http.StatusTooManyRequests, "")
				return
			}
		}
		res := g.auth.APIKey(r)
		// A caller that hung up mid-request fails the lookup on its dead context;
		// that is no wrong key, so it neither counts toward the lock nor gets 401.
		if res.Status != identity.KeyValid && r.Context().Err() != nil {
			c.AbortWithStatus(failure.StatusClientClosed)
			return
		}
		if throttled && res.Status == identity.KeyInvalid {
			limiter.KeyFailed(r)
		}
		keyExpired = res.Status == identity.KeyExpired
		switch {
		case res.Status == identity.KeyValid:
			keyOK, caller = true, res.Caller
		case local && !g.auth.RequireAPIKey(r.Context()):
			keyOK, caller = true, identity.AnonymousLocal()
		}
	}

	switch decide(class, local, signedIn, anonymousOK, keyOK) {
	case verdictAllow:
		if class == ClassLLM {
			WithCaller(c, caller)
		}
		// A local request let through with login off acts as the admin: that
		// switch already says this machine is trusted.
		role := auth.RoleAdmin
		if signedIn {
			role = who.Role
			WithSession(c, who)
		}
		// A public route needs no session, so the role has nothing to narrow: a
		// signed-in user would otherwise be refused what an anonymous caller gets.
		// A client route is opened by its API key, so a dashboard cookie riding
		// along with it must not narrow it either.
		if class != ClassPublic && class != ClassLLM && !roleAllows(role, r.Method, r.URL.Path) {
			deny(c, http.StatusForbidden, "")
			return
		}
		c.Next()
	case verdictUnauthorized:
		msg := ""
		if class == ClassLLM {
			msg = "API key required"
			if keyExpired {
				msg = "API key expired"
			}
		}
		deny(c, http.StatusUnauthorized, msg)
	case verdictForbidden:
		deny(c, http.StatusForbidden, "Local access only")
	case verdictLogin:
		c.Redirect(http.StatusFound, "/login")
		c.Abort()
	default:
		deny(c, http.StatusForbidden, "")
	}
}

// unrouted picks the class for a path that matched no route. A path some public
// route owns stays public, so a wrong method on it is told apart from a missing
// path; every other path is classed by its prefix.
func (g *Guard) unrouted(path string) Class {
	rs := strings.Split(path, "/")
	for _, sh := range g.shapes {
		if sh.class == ClassPublic && matchSegs(sh.segs, rs) {
			return ClassPublic
		}
	}
	return unroutedClass(path)
}

// Fallback answers a request no route matched. It is reached only by callers
// the guard let through, so it may say a path exists under another method:
// 405 with Allow, else 404. gin's own 405 is left off because it sets Allow
// before any middleware runs, so a caller the guard refuses would read it.
func (g *Guard) Fallback() gin.HandlerFunc {
	return func(c *gin.Context) {
		if allowed := g.allowedMethods(c.Request.URL.Path); len(allowed) > 0 {
			c.Header("Allow", strings.Join(allowed, ", "))
			deny(c, http.StatusMethodNotAllowed, "")
			return
		}
		deny(c, http.StatusNotFound, "Not found")
	}
}

func (g *Guard) allowedMethods(path string) []string {
	rs := strings.Split(path, "/")
	var out []string
	for _, sh := range g.shapes {
		if matchSegs(sh.segs, rs) {
			out = append(out, sh.method)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// matchSegs reports whether a request path, split on "/", fits a route pattern
// split the same way: :name matches one segment, *name matches the rest.
func matchSegs(ps, rs []string) bool {
	for i, seg := range ps {
		if strings.HasPrefix(seg, "*") {
			return i < len(rs)
		}
		if i >= len(rs) {
			return false
		}
		if strings.HasPrefix(seg, ":") {
			if rs[i] == "" {
				return false
			}
			continue
		}
		if seg != rs[i] {
			return false
		}
	}
	return len(ps) == len(rs)
}
