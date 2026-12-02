// WP Maintainer - WordPress maintenance orchestration.
// Copyright (c) 2026 Kevin Pirnie <iam@kevinpirnie.com>
// Licensed under the MIT License. See LICENSE for the full license text.

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"time"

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
	dataDir := flags.String("data-dir", "/data", "private directory for application state")
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: wp-maintainer [-data-dir PATH] init-db")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || flags.Arg(0) != "init-db" {
		flags.Usage()
		return fmt.Errorf("expected the init-db command")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	db, err := store.Open(ctx, *dataDir)
	if err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close SQLite: %w", err)
	}
	fmt.Println("Database initialized.")
	return nil
}
