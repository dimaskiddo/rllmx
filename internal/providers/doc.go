// Package providers wires the data stores, the console filter and the cache into
// the application. New builds them in order; anything that takes a lock, opens
// a store or listens runs in a runner, so every command builds only the ones it
// needs.
package providers
