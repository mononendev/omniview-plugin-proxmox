package nodeaccesstest

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Jump is an SSH server on 127.0.0.1 that only forwards TCP (direct-tcpip),
// as a jump host does. It has several host keys and can rekey after as few
// bytes as x/crypto allows, so a route through it sees host-key callbacks of
// the jump at any time, also during the handshake of the hop behind it.
type Jump struct {
	// Keys are the host keys: ed25519, ECDSA P-256 and ECDSA P-384.
	Keys []ssh.Signer
	Port uint16
}

// StartJump runs a jump host that accepts the public keys in authorized and
// rekeys after rekey bytes (zero keeps x/crypto's default; x/crypto raises
// values below its minimum to it).
func StartJump(t *testing.T, rekey uint64, authorized ...ssh.PublicKey) *Jump {
	t.Helper()
	config := &ssh.ServerConfig{
		Config: ssh.Config{RekeyThreshold: rekey},
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			for _, a := range authorized {
				if string(a.Marshal()) == string(key.Marshal()) {
					return &ssh.Permissions{}, nil
				}
			}
			return nil, errUnauthorized
		},
	}
	j := &Jump{}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	private := []any{edKey}
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384()} {
		key, err := ecdsa.GenerateKey(curve, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		private = append(private, key)
	}
	for _, key := range private {
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		config.AddHostKey(signer)
		j.Keys = append(j.Keys, signer)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	j.Port = uint16(listener.Addr().(*net.TCPAddr).Port)
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go forward(raw, config)
		}
	}()
	return j
}

// Address is 127.0.0.1:port.
func (j *Jump) Address() string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(j.Port))) }

// KnownHostsLine is the known_hosts line of key i.
func (j *Jump) KnownHostsLine(i int) string {
	return knownhosts.Line([]string{knownhosts.Normalize(j.Address())}, j.Keys[i].PublicKey())
}

func forward(raw net.Conn, config *ssh.ServerConfig) {
	conn, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		_ = raw.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(requests)
	for nc := range channels {
		if nc.ChannelType() != "direct-tcpip" {
			_ = nc.Reject(ssh.UnknownChannelType, "only forwarding")
			continue
		}
		payload := nc.ExtraData()
		if len(payload) < 4 {
			_ = nc.Reject(ssh.ConnectionFailed, "bad request")
			continue
		}
		hostLength := binary.BigEndian.Uint32(payload)
		if uint32(len(payload)) < 8+hostLength {
			_ = nc.Reject(ssh.ConnectionFailed, "bad request")
			continue
		}
		host := string(payload[4 : 4+hostLength])
		port := binary.BigEndian.Uint32(payload[4+hostLength:])
		destination, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			_ = nc.Reject(ssh.ConnectionFailed, "unreachable")
			continue
		}
		channel, channelRequests, err := nc.Accept()
		if err != nil {
			_ = destination.Close()
			continue
		}
		go ssh.DiscardRequests(channelRequests)
		go func() { _, _ = io.Copy(channel, destination); _ = channel.Close() }()
		go func() { _, _ = io.Copy(destination, channel); _ = destination.Close() }()
	}
}
