// Command web serves Goaler over HTTP.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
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

func main() {
	addr := flag.String("addr", envString("GOALER_ADDR", ":8080"), "listen address")
	dbPath := flag.String("db", envString("GOALER_DB", "goaler.db"), "SQLite database path")
	allowSignup := flag.Bool("allow-signup", envBool("GOALER_ALLOW_SIGNUP", true), "allow new user sign-ups")
	publicURL := flag.String("public-url", envString("GOALER_PUBLIC_URL", ""), "canonical public URL (e.g. https://goaler.bulgaaw.com)")
	githubURL := flag.String("github-url", envString("GOALER_GITHUB_URL", "https://github.com/bulgadev/goaler"), "GitHub repository URL")
	trustProxy := flag.Bool("trust-proxy", envBool("GOALER_TRUST_PROXY", false), "trust X-Forwarded-Proto and CF-Connecting-IP headers")

	// One-shot administrative flags (exit after running).
	createUser := flag.String("create-user", "", "create a user account and exit (provide password via GOALER_USER_PASSWORD)")
	userEmail := flag.String("user-email", "", "optional email when using -create-user")
	userTZ := flag.String("user-tz", "UTC", "IANA timezone when using -create-user")
	claimLegacy := flag.String("claim-legacy-to", "", "assign pre-multiuser rows (user_id=0) to this username and exit")
	flag.Parse()

	s, err := store.Open(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	if *createUser != "" {
		password := os.Getenv("GOALER_USER_PASSWORD")
		if password == "" {
			log.Fatal("GOALER_USER_PASSWORD must be set when using -create-user")
		}
		svc := auth.New(s)
		u, err := svc.Register(*createUser, password, *userEmail, *userTZ)
		if err != nil {
			if errors.Is(err, store.ErrUsernameTaken) {
				log.Fatalf("user %q already exists", *createUser)
			}
			log.Fatal(err)
		}
		fmt.Printf("created user %q (id=%d, tz=%s)\n", u.Username, u.ID, u.Timezone)
		if *claimLegacy == "" {
			return
		}
	}

	if *claimLegacy != "" {
		u, err := s.UserByUsername(*claimLegacy)
		if err != nil {
			log.Fatalf("lookup user %q: %v", *claimLegacy, err)
		}
		st, err := s.ClaimLegacyData(u.ID)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("claimed legacy data for %q (id=%d): goals=%d notes=%d folders=%d docs=%d settings=%d\n",
			u.Username, u.ID, st.Goals, st.Notes, st.Folders, st.Docs, st.Settings)
		return
	}

	// Periodically prune expired login sessions.
	go func() {
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			_ = s.PruneExpiredSessions()
		}
	}()

	h := web.NewHandler(
		s,
		web.WithAllowSignup(*allowSignup),
		web.WithPublicURL(*publicURL),
		web.WithGitHubURL(*githubURL),
		web.WithTrustProxy(*trustProxy),
	)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Printf("goaler listening on %s (db: %s, allow-signup: %v)", *addr, *dbPath, *allowSignup)
	log.Fatal(srv.ListenAndServe())
}
