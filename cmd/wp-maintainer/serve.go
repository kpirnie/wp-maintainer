// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/broker"
	"github.com/kpirnie/wp-maintainer/internal/inventory"
	"github.com/kpirnie/wp-maintainer/internal/schedule"
	"github.com/kpirnie/wp-maintainer/internal/secrets"
	"github.com/kpirnie/wp-maintainer/internal/server"
	"github.com/kpirnie/wp-maintainer/internal/store"
)

func serve(addr, origin, cert, certKey, dataDir, encryptionKey, sitesRoot, brokerSocket, brokerToken string) error {
	if cert == "" || certKey == "" {
		return fmt.Errorf("serve requires a TLS certificate and private key")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	db, err := store.Open(startup, dataDir)
	cancel()
	if err != nil {
		return err
	}
	defer db.Close()

	vault, err := secrets.Open(db, encryptionKey)
	if err != nil {
		return err
	}
	var execution *broker.Client
	if brokerSocket != "" || brokerToken != "" {
		if !filepath.IsAbs(brokerSocket) || filepath.Clean(brokerSocket) != brokerSocket || brokerToken == "" {
			return fmt.Errorf("configure both a canonical absolute broker socket and a token file")
		}
		token, err := broker.ReadToken(brokerToken)
		if err != nil {
			return fmt.Errorf("read broker token: %w", err)
		}
		execution = broker.NewClient(brokerSocket, token)
	}
	handler, err := server.New(auth.New(db, vault), inventory.New(db), schedule.NewService(db), execution, origin, sitesRoot)
	if err != nil {
		return err
	}

	web := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 * 1024,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	done := make(chan error, 1)
	go func() {
		done <- web.ListenAndServeTLS(cert, certKey)
	}()

	select {
	case err := <-done:
		return fmt.Errorf("serve HTTPS: %w", err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := web.Shutdown(shutdown); err != nil {
			web.Close()
			return fmt.Errorf("shut down HTTPS: %w", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve HTTPS: %w", err)
		}
		return nil
	}
}
