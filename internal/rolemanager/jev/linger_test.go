package jev

import "time"

// The batch tests start their checks from goroutines and expect them in one
// request. Under -coverprofile on a busy runner those goroutines can arrive
// further apart than the production linger, so the tests wait longer.
func init() { batchLinger = 250 * time.Millisecond }
