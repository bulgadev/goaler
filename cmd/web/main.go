// Command web serves Goaler over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"goaler/internal/auth"
	"goaler/internal/store"
	"goaler/internal/web"
)

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

// claim moves pre-multiuser rows into u, encrypting them when dek is set.
func claim(s *store.Store, u *store.User, dek []byte) {
	st, err := s.ClaimLegacyData(u.ID, dek)
	if err != nil {
		log.Fatal(err)
	}
	state := "plaintext until first login"
	if dek != nil {
		state = "encrypted"
	}
	fmt.Printf("claimed legacy data for %q (id=%d, %s): goals=%d notes=%d folders=%d docs=%d settings=%d\n",
		u.Username, u.ID, state, st.Goals, st.Notes, st.Folders, st.Docs, st.Settings)
}

func main() {
	addr := flag.String("addr", envString("GOALER_ADDR", ":8080"), "listen address")
	dbPath := flag.String("db", envString("GOALER_DB", "goaler.db"), "SQLite database path")
	allowSignup := flag.Bool("allow-signup", envBool("GOALER_ALLOW_SIGNUP", true), "allow new user sign-ups")
	enableMCP := flag.Bool("enable-mcp", envBool("GOALER_ENABLE_MCP", true), "expose opt-in remote MCP and OAuth 2.1 endpoints (still off per user until enabled in Settings)")
	publicURL := flag.String("public-url", envString("GOALER_PUBLIC_URL", ""), "canonical public URL (e.g. https://goaler.bulgaaw.com)")
	githubURL := flag.String("github-url", envString("GOALER_GITHUB_URL", "https://github.com/bulgadev/goaler"), "GitHub repository URL")
	trustProxy := flag.Bool("trust-proxy", envBool("GOALER_TRUST_PROXY", false), "behind a reverse proxy: trust X-Forwarded-Proto and the rightmost X-Forwarded-For hop (CF-Connecting-IP if no X-Forwarded-For)")

	// One-shot administrative flags (exit after running).
	createUser := flag.String("create-user", "", "create a user account and exit (provide password via GOALER_USER_PASSWORD)")
	userEmail := flag.String("user-email", "", "optional email when using -create-user")
	userTZ := flag.String("user-tz", "UTC", "IANA timezone when using -create-user")
	claimLegacy := flag.String("claim-legacy-to", "", "assign pre-multiuser rows (user_id=0) to this username and exit (encrypted accounts also need GOALER_USER_PASSWORD)")
	vacuum := flag.Bool("vacuum", false, "rewrite the database without free pages (VACUUM + WAL truncate), scrubbing deleted or pre-encryption plaintext, and exit")
	flag.Parse()

	s, err := store.Open(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	if *vacuum {
		if err := s.ScrubFreePages(); err != nil {
			s.Close()
			log.Fatal(err)
		}
		fmt.Printf("scrubbed free pages of %s\n", *dbPath)
		return
	}

	if *createUser != "" {
		password := os.Getenv("GOALER_USER_PASSWORD")
		if password == "" {
			log.Fatal("GOALER_USER_PASSWORD must be set when using -create-user")
		}
		svc := auth.New(s)
		un, err := svc.Register(*createUser, password, *userEmail, *userTZ)
		if err != nil {
			if errors.Is(err, store.ErrUsernameTaken) {
				log.Fatalf("user %q already exists", *createUser)
			}
			log.Fatal(err)
		}
		u := un.User
		fmt.Printf("created user %q (id=%d, tz=%s)\n", u.Username, u.ID, u.Timezone)
		fmt.Printf("\nRecovery key (shown once, not stored anywhere):\n\n    %s\n\n", un.RecoveryKey)
		fmt.Println("Save it somewhere safe. Without the password or this key, the account's data cannot be decrypted.")
		fmt.Println("The web app asks the user to confirm (or replace) this key on first sign-in.")
		switch {
		case *claimLegacy == "":
			un.Close()
			return
		case strings.EqualFold(*claimLegacy, u.Username):
			// Claim straight into the account just created, with its key.
			claim(s, u, un.DEK)
			un.Close()
			return
		}
		un.Close() // claiming into another account: handled below
	}

	if *claimLegacy != "" {
		u, err := s.UserByUsername(*claimLegacy)
		if err != nil {
			log.Fatalf("lookup user %q: %v", *claimLegacy, err)
		}
		if !u.Encrypted() {
			// Rows stay plaintext until the account's first login upgrades it.
			claim(s, u, nil)
			return
		}
		password := os.Getenv("GOALER_USER_PASSWORD")
		if password == "" {
			log.Fatalf("user %q is encrypted: set GOALER_USER_PASSWORD to unlock its key", u.Username)
		}
		un, _, err := auth.New(s).Login(u.Username, password, "cli")
		if err != nil {
			log.Fatalf("unlock %q: %v", u.Username, err)
		}
		defer un.Close()
		claim(s, un.User, un.DEK)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Periodically prune expired login sessions until shutdown.
	pruneDone := make(chan struct{})
	go func() {
		defer close(pruneDone)
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.PruneExpiredSessions()
			}
		}
	}()

	h := web.NewHandler(
		s,
		web.WithAllowSignup(*allowSignup),
		web.WithEnableMCP(*enableMCP),
		web.WithPublicURL(*publicURL),
		web.WithGitHubURL(*githubURL),
		web.WithTrustProxy(*trustProxy),
	)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("goaler listening on %s (db: %s, allow-signup: %v, enable-mcp: %v)", *addr, *dbPath, *allowSignup, *enableMCP)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()

	var runErr error
	select {
	case err := <-serveErr:
		runErr = err // listener failed (e.g. address in use)
	case <-ctx.Done():
		log.Print("shutting down…")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
		cancel()
		if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	stop()
	<-pruneDone
	if runErr != nil && !errors.Is(runErr, http.ErrServerClosed) {
		s.Close()
		log.Fatal(runErr)
	}
	// Deferred s.Close() runs here, after in-flight requests have drained.
}
