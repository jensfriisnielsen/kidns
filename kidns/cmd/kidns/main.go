// Command kidns runs the kidns glue service: a scheduler, a log-poll alerter, and a REST
// API + (eventually) mobile UI, all driving a local Technitium DNS Server.
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/alerter"
	"github.com/jensfriisnielsen/kidns/internal/api"
	"github.com/jensfriisnielsen/kidns/internal/config"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/store"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

var version = "dev" // overridden via -ldflags at build time, see pkgs/glue.nix

const gracefulShutdownTimeout = 10 * time.Second

func main() {
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}

	var err error
	switch cmd {
	case "serve":
		err = runServe(args)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (expected \"serve\" or \"version\")\n", cmd)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runServe(args []string) error {
	cfg, err := config.Load(args)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer st.Close()

	tc := technitium.NewClient(cfg.TechnitiumBaseURL, cfg.TechnitiumAPIToken, cfg.TechnitiumLogAppName, cfg.TechnitiumLogAppClassPath)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()

	sched := scheduler.New(st, tc, cfg.ScheduleTickInterval)
	go sched.Run(ctx)

	al := alerter.New(st, tc, cfg.NtfyURL, cfg.NtfyTopic, cfg.NtfyAuthToken, cfg.LogPollInterval)
	go al.Run(ctx)

	srv := api.NewServer(st, tc, sched, cfg)

	addr := net.JoinHostPort(cfg.ListenAddress, strconv.Itoa(cfg.Port))
	httpServer := &http.Server{
		Addr:    addr,
		Handler: srv.Handler(),
	}

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- httpServer.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
		defer shutdownCancel()
		return httpServer.Shutdown(shutdownCtx)
	case err := <-serveErrCh:
		if err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	}
}
