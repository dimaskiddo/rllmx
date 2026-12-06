package cache

import (
	"context"
	"crypto/tls"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// keyPrefix keeps the shared store from colliding with another program using
// the same database.
const keyPrefix = "rllmx_cache:"

// RedisOptions names one server. TLS is verified by the caller that builds it;
// the store is built only after the server answered a ping.
type RedisOptions struct {
	Addr     string
	Username string
	Password string
	DB       int
	TLS      *tls.Config
	// Log receives the client library's own lines, which it writes to standard
	// error otherwise. nil leaves that default.
	Log func(format string, args ...any)
}

// printfLog adapts a printf-style function to the library's logger.
type printfLog func(format string, args ...any)

func (p printfLog) Printf(_ context.Context, format string, v ...any) { p(format, v...) }

// pingTimeout bounds the check that decides whether the shared store is used.
const pingTimeout = 3 * time.Second

// opTimeout bounds one dial, read or write. The cache fails open, so a server
// that stopped answering must cost a request a second, not go-redis's default
// of three retries on top of a slow read.
const opTimeout = time.Second

// NewRedis connects and pings. A failure leaves the caller with no shared
// store, so the cache fails open instead of handing every call a dead client.
func NewRedis(ctx context.Context, o RedisOptions) (Store, error) {
	if o.Log != nil {
		redis.SetLogger(printfLog(o.Log))
	}
	c := redis.NewUniversalClient(&redis.UniversalOptions{
		Addrs:           []string{o.Addr},
		Username:        o.Username,
		Password:        o.Password,
		DB:              o.DB,
		TLSConfig:       o.TLS,
		DisableIdentity: true,
		DialTimeout:     opTimeout,
		ReadTimeout:     opTimeout,
		WriteTimeout:    opTimeout,
		MaxRetries:      -1,
	})
	pctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := c.Ping(pctx).Err(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return &redisStore{c: c}, nil
}

type redisStore struct {
	c redis.UniversalClient
}

func (r *redisStore) key(key string) string { return keyPrefix + key }

// Close releases the connection pool.
func (r *redisStore) Close() error { return r.c.Close() }

func (r *redisStore) Get(key string) any {
	v, err := r.c.Get(context.Background(), r.key(key)).Result()
	if err != nil {
		return nil
	}
	return v
}

func (r *redisStore) Put(key string, value any, ttl time.Duration) error {
	return r.c.Set(context.Background(), r.key(key), value, ttl).Err()
}

func (r *redisStore) Add(key string, value any, ttl time.Duration) bool {
	ok, err := r.c.SetNX(context.Background(), r.key(key), value, ttl).Result()
	return err == nil && ok
}

func (r *redisStore) Has(key string) bool {
	n, err := r.c.Exists(context.Background(), r.key(key)).Result()
	return err == nil && n > 0
}

func (r *redisStore) Forget(key string) bool {
	return r.c.Del(context.Background(), r.key(key)).Err() == nil
}

func (r *redisStore) Increment(key string) (int64, error) {
	return r.c.Incr(context.Background(), r.key(key)).Result()
}

func (r *redisStore) GetInt64(key string) int64 {
	v, err := r.c.Get(context.Background(), r.key(key)).Result()
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}
