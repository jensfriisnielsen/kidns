// Command kidns runs the kidns glue service: a scheduler, a log-poll alerter, and a REST
// API + (eventually) mobile UI, all driving a local Technitium DNS Server.
//
// Subcommands:
//
//	kidns serve    - run the service (default)
//	kidns export   - render the policy state to the git-synced YAML document
//	kidns import   - rebuild the store from such a document (disaster recovery)
//	kidns sync     - one-shot: render + commit + push the state to a git tree
//	kidns version  - print the build version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/alerter"
	"github.com/jensfriisnielsen/kidns/internal/api"
	"github.com/jensfriisnielsen/kidns/internal/auth"
	"github.com/jensfriisnielsen/kidns/internal/config"
	"github.com/jensfriisnielsen/kidns/internal/oidc"
	"github.com/jensfriisnielsen/kidns/internal/scheduler"
	"github.com/jensfriisnielsen/kidns/internal/state"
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
	case "export":
		err = runExport(args)
	case "import":
		err = runImport(args)
	case "sync":
		err = runSync(args)
	case "passwd":
		err = runPasswd(args)
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (expected serve, export, import, sync, passwd or version)\n", cmd)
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

	if cfg.GitStateDir != "" {
		com := &state.Committer{
			Dir:         cfg.GitStateDir,
			File:        cfg.GitStateFile,
			Branch:      cfg.GitStateBranch,
			Remote:      cfg.GitStateRemote,
			AuthorName:  cfg.GitStateAuthorName,
			AuthorEmail: cfg.GitStateAuthorEmail,
		}
		syncer := state.NewSyncer(st, com, cfg.GitSyncInterval)
		go syncer.Run(ctx)
		log.Printf("kidns: git state sync enabled (%s -> %s:%s every %s)",
			filepath.Join(cfg.GitStateDir, cfg.GitStateFile), cfg.GitStateRemote, cfg.GitStateBranch, cfg.GitSyncInterval)
	}

	// Single sign-on is optional: a discovery failure logs and leaves the local
	// password path working rather than refusing to start.
	var idp *oidc.Provider
	if cfg.OIDCIssuer != "" && cfg.OIDCClientID != "" {
		discoveryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		p, err := oidc.New(discoveryCtx, oidc.Config{
			Issuer:       cfg.OIDCIssuer,
			ClientID:     cfg.OIDCClientID,
			ClientSecret: cfg.OIDCClientSecret,
			RedirectURL:  cfg.OIDCRedirectURL,
			AdminGroup:   cfg.OIDCAdminGroup,
		})
		cancel()
		if err != nil {
			log.Printf("kidns: single sign-on disabled: %v", err)
		} else {
			idp = p
			log.Printf("kidns: single sign-on enabled (issuer %s)", cfg.OIDCIssuer)
		}
	}

	srv := api.NewServer(st, tc, sched, cfg, idp)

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

// runExport renders the current policy state to the git-synced document.
func runExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("GLUE_DB_PATH", "kidns.db"), "path to the SQLite database file")
	out := fs.String("out", "-", `output file, or "-" for stdout`)
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer st.Close()

	doc, err := state.Snapshot(st)
	if err != nil {
		return err
	}
	content, err := state.Render(doc)
	if err != nil {
		return err
	}

	if *out == "-" {
		_, err = os.Stdout.Write(content)
		return err
	}
	return os.WriteFile(*out, content, 0o644)
}

// runImport rebuilds the store from a state document (disaster recovery).
func runImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("GLUE_DB_PATH", "kidns.db"), "path to the SQLite database file")
	in := fs.String("in", "-", `input file, or "-" for stdin`)
	if err := fs.Parse(args); err != nil {
		return err
	}

	var data []byte
	var err error
	if *in == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(*in)
	}
	if err != nil {
		return fmt.Errorf("reading state document: %w", err)
	}

	doc, err := state.Parse(data)
	if err != nil {
		return err
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer st.Close()

	if err := state.Apply(st, doc); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "imported %d profile(s), %d device(s), %d blocklist(s), %d allowlist(s)\n",
		len(doc.Profiles), len(doc.Devices), len(doc.Blocklists), len(doc.Allowlists))
	return nil
}

// runSync performs a single render-and-push of the state into a git tree.
func runSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("GLUE_DB_PATH", "kidns.db"), "path to the SQLite database file")
	dir := fs.String("git-dir", envOr("GLUE_GIT_STATE_DIR", ""), "git working tree to mirror the policy state into (required)")
	file := fs.String("git-file", envOr("GLUE_GIT_STATE_FILE", "state.yaml"), "state file path, relative to --git-dir")
	branch := fs.String("git-branch", envOr("GLUE_GIT_STATE_BRANCH", "main"), "branch to push to")
	remote := fs.String("git-remote", envOr("GLUE_GIT_STATE_REMOTE", "origin"), "git remote to push to")
	authorName := fs.String("git-author-name", envOr("GLUE_GIT_STATE_AUTHOR_NAME", "kidns"), "commit author name")
	authorEmail := fs.String("git-author-email", envOr("GLUE_GIT_STATE_AUTHOR_EMAIL", "kidns@localhost"), "commit author email")
	noCommit := fs.Bool("no-commit", false, "write the state file without committing or pushing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("--git-dir (or GLUE_GIT_STATE_DIR) is required")
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer st.Close()

	if *noCommit {
		doc, err := state.Snapshot(st)
		if err != nil {
			return err
		}
		content, err := state.Render(doc)
		if err != nil {
			return err
		}
		abs := filepath.Join(*dir, *file)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(abs, content, 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", abs, "(no commit)")
		return nil
	}

	com := &state.Committer{
		Dir:         *dir,
		File:        *file,
		Branch:      *branch,
		Remote:      *remote,
		AuthorName:  *authorName,
		AuthorEmail: *authorEmail,
	}
	syncer := state.NewSyncer(st, com, 0)
	committed, err := syncer.SyncOnce(context.Background())
	if err != nil {
		return err
	}
	if committed {
		fmt.Println("committed and pushed state")
	} else {
		fmt.Println("state unchanged; nothing to commit")
	}
	return nil
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// runPasswd creates a user (if absent) and sets their local password. Local
// passwords are the pre-OIDC / break-glass path; OIDC users never need one.
// Doubles as user creation so a family member can be provisioned today.
func runPasswd(args []string) error {
	fs := flag.NewFlagSet("passwd", flag.ContinueOnError)
	dbPath := fs.String("db", envOr("GLUE_DB_PATH", "kidns.db"), "path to the SQLite database file")
	username := fs.String("username", "", "user to create or update (required)")
	password := fs.String("password", "", "the password (prefer --password-stdin so it stays out of the shell history)")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from stdin")
	role := fs.String("role", "", "role for a NEW user: admin or user (default user)")
	profile := fs.String("profile", "", "the user's default profile (they also become one of its owners)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *username == "" {
		return errors.New("--username is required")
	}
	pw := *password
	if *passwordStdin {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("reading password from stdin: %w", err)
		}
		pw = strings.TrimRight(string(b), "\r\n")
	}
	if pw == "" {
		return errors.New("a password is required (--password or --password-stdin)")
	}
	if *role != "" && *role != store.RoleAdmin && *role != store.RoleUser {
		return fmt.Errorf("--role must be %q or %q", store.RoleAdmin, store.RoleUser)
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("opening store: %w", err)
	}
	defer st.Close()

	var profileID *int64
	if *profile != "" {
		profiles, err := st.ListProfiles()
		if err != nil {
			return err
		}
		for _, p := range profiles {
			if p.Name == *profile {
				id := p.ID
				profileID = &id
			}
		}
		if profileID == nil {
			return fmt.Errorf("no profile named %q", *profile)
		}
	}

	user, err := st.GetUserByUsername(*username)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// No role or profile is posted unless it was asked for: the CLI carries no
		// default of its own, and the store applies its own (role "user").
		user = &store.User{Username: *username, Role: *role, ProfileID: profileID, PasswordHash: auth.HashPassword(pw)}
		if err := st.CreateUser(user); err != nil {
			return fmt.Errorf("creating user: %w", err)
		}
		fmt.Fprintf(os.Stderr, "created user %q (role %s)\n", user.Username, user.Role)
	case err != nil:
		return err
	default:
		user.PasswordHash = auth.HashPassword(pw)
		if *role != "" {
			user.Role = *role
		}
		if profileID != nil {
			user.ProfileID = profileID
		}
		if err := st.UpdateUser(user); err != nil {
			return fmt.Errorf("updating user: %w", err)
		}
		fmt.Fprintf(os.Stderr, "updated %q (role %s)\n", user.Username, user.Role)
	}
	return nil
}
