// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package broker

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (e Engine) runTunneledGit(ctx context.Context, workspace, scratch string, remote *remoteProbe, operation ...string) ([]byte, error) {
	if remote == nil || scratch == "" {
		return nil, errors.New("Git HTTPS requires a pinned remote and private checkout")
	}
	if err := safeDirectory(scratch); err != nil {
		return nil, err
	}
	gitDir := filepath.Join(scratch, ".git")
	info, err := os.Lstat(gitDir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("Git HTTPS requires a real scratch Git directory")
	}
	_, port, err := net.SplitHostPort(remote.target)
	if err != nil {
		return nil, err
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, err
	}
	if len(remote.caPEM) != 0 {
		if err := os.WriteFile(filepath.Join(gitDir, "wpm-ca.pem"), remote.caPEM, 0600); err != nil {
			return nil, err
		}
		operation = append([]string{"-c", "http.sslCAInfo=/scratch/.git/wpm-ca.pem"}, operation...)
	}
	socket := filepath.Join(gitDir, "wpm-egress.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveGitTunnel(ctx, listener, remote.repo.Hostname(), uint16(number), remote.target)
	}()
	defer func() {
		cancel()
		<-done
	}()
	return e.runGitJob(ctx, workspace, scratch, true, operation...)
}

// serveGitTunnel forwards SOCKS5 CONNECT requests for one configured Git
// hostname and port to the broker-pinned address. TLS stays end to end.
func serveGitTunnel(ctx context.Context, listener net.Listener, hostname string, port uint16, target string) {
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	defer listener.Close()
	slots := make(chan struct{}, 2)
	var handlers sync.WaitGroup
	defer handlers.Wait()
	for {
		local, err := listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			handlers.Go(func() {
				defer func() { <-slots }()
				tunnelGitConnection(ctx, local, hostname, port, target)
			})
		default:
			local.Close()
		}
	}
}

func tunnelGitConnection(ctx context.Context, local net.Conn, hostname string, port uint16, target string) {
	defer local.Close()
	stop := context.AfterFunc(ctx, func() { local.Close() })
	defer stop()
	local.SetDeadline(time.Now().Add(5 * time.Second))
	if !readGitTunnelRequest(local, hostname, port) {
		return
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	upstream, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		writeGitTunnelReply(local, 5)
		return
	}
	defer upstream.Close()
	cancelUpstream := context.AfterFunc(ctx, func() { upstream.Close() })
	defer cancelUpstream()
	if !writeGitTunnelReply(local, 0) {
		return
	}
	local.SetDeadline(time.Time{})
	var upload sync.WaitGroup
	upload.Go(func() {
		_, _ = io.Copy(upstream, local)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
	})
	_, _ = io.Copy(local, upstream)
	local.Close()
	upstream.Close()
	upload.Wait()
}

func readGitTunnelRequest(conn net.Conn, hostname string, port uint16) bool {
	var greeting [2]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting[0] != 5 || greeting[1] == 0 {
		return false
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return false
	}
	noAuth := false
	for _, method := range methods {
		if method == 0 {
			noAuth = true
			break
		}
	}
	if !noAuth {
		_, _ = conn.Write([]byte{5, 255})
		return false
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return false
	}
	var request [5]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil {
		return false
	}
	// Accept a hostname and CONNECT only. Caller-supplied addresses are never dialed.
	if request[0] != 5 || request[1] != 1 || request[2] != 0 || request[3] != 3 || request[4] == 0 {
		writeGitTunnelReply(conn, 2)
		return false
	}
	address := make([]byte, int(request[4])+2)
	if _, err := io.ReadFull(conn, address); err != nil {
		return false
	}
	name := string(address[:len(address)-2])
	if !strings.EqualFold(name, hostname) || binary.BigEndian.Uint16(address[len(address)-2:]) != port {
		writeGitTunnelReply(conn, 2)
		return false
	}
	return true
}

func writeGitTunnelReply(conn net.Conn, status byte) bool {
	_, err := conn.Write([]byte{5, status, 0, 1, 0, 0, 0, 0, 0, 0})
	return err == nil
}
