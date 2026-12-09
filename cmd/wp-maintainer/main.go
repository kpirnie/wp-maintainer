// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/kpirnie/wp-maintainer/internal/auth"
	"github.com/kpirnie/wp-maintainer/internal/secrets"
	"github.com/kpirnie/wp-maintainer/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("wp-maintainer", flag.ContinueOnError)
	dataDir := flags.String("data-dir", "/data/state", "private directory for application state")
	keyPath := flags.String("key-file", "", "override the automatically managed vault key")
	addr := flags.String("listen", "127.0.0.1:8443", "web listen address")
	origin := flags.String("origin", "http://localhost:8443", "canonical origin (HTTPS or local HTTP)")
	cert := flags.String("tls-cert", "", "TLS certificate chain file")
	certKey := flags.String("tls-key", "", "TLS private key file")
	sitesRoot := flags.String("sites-root", "/sites", "root of explicitly mounted staging workspaces")
	brokerSocket := flags.String("broker-socket", "", "Unix socket for the execution broker")
	brokerToken := flags.String("broker-token", "", "private token file for the execution broker")
	trustedProxy := flags.String("trusted-proxy", "", "IP address of the TLS-terminating reverse proxy")
	workDir := flags.String("work-dir", "", "filesystem for scratch capacity checks, defaults to the data directory")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: wp-maintainer [options] init-db | bootstrap-admin USERNAME | serve")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() == 1 && flags.Arg(0) == "serve" {
		return serve(*addr, *origin, *cert, *certKey, *dataDir, *keyPath, *sitesRoot, *brokerSocket, *brokerToken, *trustedProxy, *workDir)
	}
	initDB := flags.NArg() == 1 && flags.Arg(0) == "init-db"
	bootstrap := flags.NArg() == 2 && flags.Arg(0) == "bootstrap-admin"
	if !initDB && !bootstrap {
		flags.Usage()
		return fmt.Errorf("expected init-db, bootstrap-admin USERNAME, or serve")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	db, err := store.Open(ctx, *dataDir)
	if err != nil {
		return err
	}
	if bootstrap {
		defer db.Close()
		vault, err := secrets.OpenManaged(db, *dataDir, *keyPath)
		if err != nil {
			return err
		}
		info, err := os.Stdin.Stat()
		if err != nil {
			return fmt.Errorf("inspect password input: %w", err)
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			return fmt.Errorf("pipe the password on standard input from a trusted secret source")
		}
		input, err := io.ReadAll(io.LimitReader(os.Stdin, 1027))
		defer clear(input)
		if err != nil {
			return fmt.Errorf("read password: %w", err)
		}
		password := bytes.TrimSuffix(bytes.TrimSuffix(input, []byte("\n")), []byte("\r"))
		if bytes.ContainsAny(password, "\r\n") {
			return fmt.Errorf("expected one password line")
		}
		enrollment, err := auth.New(db, vault).Bootstrap(ctx, flags.Arg(1), password)
		if err != nil {
			return fmt.Errorf("bootstrap administrator: %w", err)
		}
		fmt.Println("Authenticator secret", enrollment.TOTPSecret)
		fmt.Println("One-time recovery codes")
		for _, code := range enrollment.RecoveryCodes {
			fmt.Println(code)
		}
		return nil
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close SQLite: %w", err)
	}
	fmt.Println("Database initialized.")
	return nil
}
