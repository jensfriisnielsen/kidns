package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

const defaultCommitMessage = "kidns: sync DNS policy state"

// Committer writes a rendered state document into a git working tree, commits it
// only when it actually changed, and pushes. It is deliberately dependency-free
// (it shells out to git) and trusts the ambient git credentials: in production
// the service's environment supplies a deploy key or a stored token - kidns
// never holds a git secret itself.
type Committer struct {
	Dir         string // git working tree (must already be a clone with a remote)
	File        string // state file path, relative to Dir (default state.yaml)
	Branch      string // branch to push to (default: whatever HEAD is on)
	Remote      string // git remote name (default origin)
	AuthorName  string // commit identity (default: git's configured identity)
	AuthorEmail string
	Message     string // commit message (default defaultCommitMessage)
}

// Commit ensures the working tree holds `content` and commits+pushes it when it
// changed. It returns true when a commit was made. An unchanged file is a no-op.
func (c *Committer) Commit(ctx context.Context, content []byte) (bool, error) {
	if c.Dir == "" {
		return false, errors.New("state: git dir not configured")
	}
	file := c.File
	if file == "" {
		file = "state.yaml"
	}
	abs := filepath.Join(c.Dir, file)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return false, fmt.Errorf("creating state dir: %w", err)
	}
	if err := os.WriteFile(abs, content, 0o644); err != nil {
		return false, fmt.Errorf("writing state file: %w", err)
	}

	if _, err := c.git(ctx, "add", "--", file); err != nil {
		return false, fmt.Errorf("git add: %w", err)
	}

	// `diff --cached --quiet` exits 1 when there is something staged, 0 when
	// clean, >1 on error. Only 1 means "commit".
	code, out, err := c.gitCode(ctx, "diff", "--cached", "--quiet", "--", file)
	if err != nil {
		return false, fmt.Errorf("git diff: %w", err)
	}
	switch code {
	case 0:
		return false, nil // nothing changed
	case 1:
		// staged changes -> commit below
	default:
		return false, fmt.Errorf("git diff --cached --quiet exited %d: %s", code, strings.TrimSpace(out))
	}

	msg := c.Message
	if msg == "" {
		msg = defaultCommitMessage
	}
	commitArgs := make([]string, 0, 8)
	if c.AuthorName != "" {
		commitArgs = append(commitArgs, "-c", "user.name="+c.AuthorName)
	}
	if c.AuthorEmail != "" {
		commitArgs = append(commitArgs, "-c", "user.email="+c.AuthorEmail)
	}
	commitArgs = append(commitArgs, "commit", "-m", msg)
	if _, err := c.git(ctx, commitArgs...); err != nil {
		return false, fmt.Errorf("git commit: %w", err)
	}

	remote := c.Remote
	if remote == "" {
		remote = "origin"
	}
	ref := "HEAD"
	if c.Branch != "" {
		ref = "HEAD:" + c.Branch
	}
	if _, err := c.git(ctx, "push", remote, ref); err != nil {
		return false, fmt.Errorf("git push: %w", err)
	}
	return true, nil
}

func (c *Committer) git(ctx context.Context, args ...string) (string, error) {
	code, out, err := c.gitCode(ctx, args...)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("git %s exited %d: %s", args[0], code, strings.TrimSpace(out))
	}
	return out, nil
}

func (c *Committer) gitCode(ctx context.Context, args ...string) (int, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", // never block on an interactive credential prompt
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out), nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), string(out), nil
	}
	return -1, string(out), err
}

// Syncer periodically mirrors the store into git. On each tick it renders the
// current state, hashes it, and commits+pushes only when the hash changed -
// giving a natural debounce (several quick changes produce one commit) without
// needing write hooks throughout the store.
type Syncer struct {
	st   *store.Store
	com  *Committer
	tick time.Duration

	mu       sync.Mutex
	lastHash string // hash of the content at the last attempted commit
}

// NewSyncer builds a Syncer; tick <= 0 defaults to the service's cadence.
func NewSyncer(st *store.Store, com *Committer, tick time.Duration) *Syncer {
	if tick <= 0 {
		tick = 10 * time.Second
	}
	return &Syncer{st: st, com: com, tick: tick}
}

// Run syncs once immediately, then on every tick, until ctx is cancelled.
func (s *Syncer) Run(ctx context.Context) {
	if _, err := s.SyncOnce(ctx); err != nil {
		log.Printf("state: initial git sync failed: %v", err)
	}
	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := s.SyncOnce(ctx); err != nil {
				log.Printf("state: git sync failed: %v", err)
			}
		}
	}
}

// SyncOnce renders the current state and commits it if it differs from what was
// last written. Returns true when a commit+push happened.
func (s *Syncer) SyncOnce(ctx context.Context) (bool, error) {
	doc, err := Snapshot(s.st)
	if err != nil {
		return false, err
	}
	content, err := Render(doc)
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(content)
	key := hex.EncodeToString(sum[:])

	s.mu.Lock()
	unchanged := key == s.lastHash
	s.mu.Unlock()
	if unchanged {
		return false, nil
	}

	committed, err := s.com.Commit(ctx, content)
	if err != nil {
		return false, err
	}
	// Record the hash even when git found nothing new to commit (e.g. the file
	// was already correct); the document is canonical, so the hash is stable.
	s.mu.Lock()
	s.lastHash = key
	s.mu.Unlock()
	return committed, nil
}
