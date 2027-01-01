//go:build race

package main

import "time"

// startLimit is how long a test waits for a server to start. With the race
// detector every start takes many times as long.
const startLimit = 5 * time.Minute
