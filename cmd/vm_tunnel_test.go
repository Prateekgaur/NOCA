// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/NOCA/internal/vm"
	"golang.org/x/crypto/ssh"
)

func TestNoVNCTunnelExitsOnSSHDisconnect(t *testing.T) {
	for _, name := range []string{"idle", "forwarding"} {
		t.Run(name, func(t *testing.T) {
			testNoVNCTunnelSSHDisconnect(t, name == "forwarding")
		})
	}
}

func testNoVNCTunnelSSHDisconnect(t *testing.T, active bool) {
	t.Helper()
	server, addr, result, _ := startNoVNCTunnelTest(t)
	var conn net.Conn
	if active {
		conn = checkNoVNCTunnelForwarding(t, addr)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	err := waitNoVNCTunnelResult(t, result)
	// Closing a TCP transport can report EOF or a reset, depending on pending SSH traffic.
	if err == nil || !strings.Contains(err.Error(), "SSH connection closed: ") {
		t.Fatalf("tunnel error = %v, want SSH disconnect error", err)
	}
	checkNoVNCTunnelPortReleased(t, addr)
	if conn != nil {
		checkNoVNCTunnelConnectionClosed(t, conn)
	}
}

func TestNoVNCTunnelContextCancellation(t *testing.T) {
	for _, name := range []string{"idle", "forwarding"} {
		t.Run(name, func(t *testing.T) {
			testNoVNCTunnelContextCancellation(t, name == "forwarding")
		})
	}
}

func testNoVNCTunnelContextCancellation(t *testing.T, active bool) {
	t.Helper()
	server, addr, result, cancel := startNoVNCTunnelTest(t)
	var conn net.Conn
	if active {
		conn = checkNoVNCTunnelForwarding(t, addr)
	}
	cancel()
	if err := waitNoVNCTunnelResult(t, result); err != nil {
		t.Fatalf("canceled tunnel returned %v", err)
	}
	checkNoVNCTunnelPortReleased(t, addr)
	if conn != nil {
		checkNoVNCTunnelConnectionClosed(t, conn)
	}
	sshClosed := make(chan struct{})
	go func() {
		_ = server.Wait()
		close(sshClosed)
	}()
	select {
	case <-sshClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("canceled tunnel left its SSH connection open")
	}
}

func checkNoVNCTunnelConnectionClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	var buf [1]byte
	if _, err := conn.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("forwarded connection read = %v, want EOF", err)
	}
}

func checkNoVNCTunnelForwarding(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	const payload = "noVNC tunnel data"
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != payload {
		t.Fatalf("forwarded data = %q, want %q", buf, payload)
	}
	return conn
}

func checkNoVNCTunnelPortReleased(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("tunnel port was not released: %v", err)
	}
	_ = ln.Close()
}

func waitNoVNCTunnelResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("tunnel did not exit")
		return nil
	}
}

func startNoVNCTunnelTest(t *testing.T) (*ssh.ServerConn, string, <-chan error, context.CancelFunc) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, _ []byte) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	config.AddHostKey(signer)
	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshListener.Close() })
	serverReady := make(chan *ssh.ServerConn, 1)
	go serveNoVNCTunnelTest(t, sshListener, config, serverReady)

	localListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := localListener.Addr().String()
	port := localListener.Addr().(*net.TCPAddr).Port
	_ = localListener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- runNoVNCTunnel(ctx, noVNCTunnelOptions{
			Record: vm.Record{
				Address: "127.0.0.1", Port: sshListener.Addr().(*net.TCPAddr).Port,
				Username: "test", Password: "test",
			},
			LocalPort: port,
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("tunnel did not stop during cleanup")
		}
	})
	var server *ssh.ServerConn
	select {
	case server = <-serverReady:
	case <-time.After(5 * time.Second):
		t.Fatal("SSH server did not become ready")
	}
	t.Cleanup(func() { _ = server.Close() })
	if err := waitForLocalTCPPort("127.0.0.1", port, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	return server, addr, result, cancel
}

func serveNoVNCTunnelTest(t *testing.T, ln net.Listener, config *ssh.ServerConfig, ready chan<- *ssh.ServerConn) {
	t.Helper()
	conn, err := ln.Accept()
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = conn.Close() }()
	server, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		t.Error(err)
		return
	}
	defer func() { _ = server.Close() }()
	go ssh.DiscardRequests(requests)
	ready <- server
	for newChannel := range channels {
		if newChannel.ChannelType() != "direct-tcpip" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "expected TCP forwarding")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue // The test may close SSH while the readiness probe is being accepted.
		}
		go ssh.DiscardRequests(requests)
		go func() {
			defer func() { _ = channel.Close() }()
			_, _ = io.Copy(channel, channel)
		}()
	}
}
