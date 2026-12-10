package settings

import (
	"errors"
	"time"
)

const (
	minSessionTTL = 5 * time.Minute
	maxSessionTTL = 30 * 24 * time.Hour
	// minJWTSecret is the shortest secret the session signer accepts.
	minJWTSecret = 32
)

// The address ceilings a stock install holds: roomy for one person running an
// agent with sub-agents, or a small team behind one address, and low enough that a
// loop or a leaked key cannot flood the providers. 0 turns each off.
const (
	defaultIPRateRPM     = 600
	defaultIPConcurrency = 32
)

// LoadAuth reads and checks what decides who may sign in. A switch that is
// neither on nor off stops the start, and a short JWT_SECRET does too: the
// secret names who may hold a session.
func LoadAuth(env Env) (Auth, error) {
	a := Auth{
		AdminUsername:   text(env, "AUTH_ADMIN_USERNAME"),
		InitialPassword: env.String("AUTH_INITIAL_PASSWORD", ""),
		APIKeySecret:    text(env, "AUTH_API_KEY_SECRET"),
		MachineIDSalt:   text(env, "AUTH_MACHINE_ID_SALT"),
		SSOAdmin:        text(env, "AUTH_SSO_ADMIN"),
		JWTSecret:       text(env, "JWT_SECRET"),
	}
	if a.AdminUsername == "" {
		a.AdminUsername = "admin"
	}
	var err error
	if a.CookieSecure, err = strictBool(env, "AUTH_COOKIE_SECURE"); err != nil {
		return Auth{}, err
	}
	if a.RefuseDefaultPassword, err = strictBool(env, "AUTH_REFUSE_DEFAULT_PASSWORD"); err != nil {
		return Auth{}, err
	}
	a.MaxUsers = number(env, "AUTH_MAX_USERS", 1, 100000, 200, &a.Notices)
	a.IPRateRPM = number(env, "AUTH_IP_RATE_LIMIT_RPM", 0, 1000000, defaultIPRateRPM, &a.Notices)
	a.IPConcurrency = number(env, "AUTH_IP_CONCURRENCY", 0, 100000, defaultIPConcurrency, &a.Notices)
	a.SessionTTL = duration(env, "AUTH_SESSION_TTL", minSessionTTL, maxSessionTTL, 24*time.Hour, &a.Notices)
	if a.JWTSecret != "" && len(a.JWTSecret) < minJWTSecret {
		return Auth{}, errors.New("settings: JWT_SECRET: must be at least 32 characters")
	}
	return a, nil
}
