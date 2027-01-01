//go:build !race

package main

import "time"

// startLimit is how long a test waits for a server to start.
const startLimit = 30 * time.Second
