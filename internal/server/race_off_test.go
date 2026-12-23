//go:build !race

package server

// raceEnabled reports whether the race detector is on (perf tests skip).
const raceEnabled = false
