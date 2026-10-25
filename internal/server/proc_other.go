//go:build !windows && !linux

package server

import "context"

// Other platforms can still manage a server through Docker or systemd-less
// process control; process and port inspection just isn't available.
func findProcess(name string) (*Proc, error)            { return nil, nil }
func killPID(ctx context.Context, pid int)              {}
func udpListening(port int) (listening, supported bool) { return false, false }
