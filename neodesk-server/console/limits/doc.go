// Package limits holds the console's rate limiters: who may ask how often.
//
// A Limiter counts requests per key in fixed windows and answers 429 with
// the RateLimit headers once a key is over its maximum (see Limiter for
// the exact rules). Counts live in memory: they are per process and gone
// after a restart.
//
// Set is the console's ten limiters, built from the environment by
// NewSet. Six of their uses are in front of every route (Set.AppLevel,
// step 11 of the pipeline, after the permission checks and before the
// client and device API routers); the others go on single routes with
// Limiter.Middleware. limits.md next to this file lists every limiter
// with its window, maximum, key, what it skips and where it applies.
//
// WANStack is everything a request on the client API port passes: its own
// headers, path list, limiters and body limits.
package limits
