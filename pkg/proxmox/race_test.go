//go:build race

package proxmox

// raceEnabled is whether the test binary runs under the race detector, whose cost of 40 TLS handshakes decides a timing.
const raceEnabled = true
