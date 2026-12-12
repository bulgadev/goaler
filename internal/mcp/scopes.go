// Package mcp implements Goaler's opt-in remote Model Context Protocol (MCP)
// server over Streamable HTTP, together with a self-contained OAuth 2.1
// authorization server (PKCE + Dynamic Client Registration) and Personal
// Access Tokens.
//
// All token types follow Goaler's zero-plaintext-DEK-at-rest vault hierarchy:
// each token splits via HKDF into a database lookup ID and a KEK that wraps
// the owning user's DEK. Users must explicitly opt in via Settings before any
// OAuth grant or MCP request is accepted.
package mcp

import (
	"slices"
	"strings"
)

const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

// AllScopes lists every scope advertised by Goaler's MCP OAuth metadata.
var AllScopes = []string{ScopeRead, ScopeWrite}

// NormalizeScope canonicalizes a space-separated OAuth scope string into
// either "read" or "read write". Write access always implies read access.
// Unknown scopes (for instance generic strings some MCP clients send by
// default) are ignored; if no known scope was requested, it defaults to
// "read write" so the user can choose read-only or read-write on the consent
// screen.
func NormalizeScope(raw string) string {
	var hasRead, hasWrite bool
	for _, tok := range strings.Fields(raw) {
		switch strings.ToLower(tok) {
		case ScopeRead, "goaler:read", "mcp:read":
			hasRead = true
		case ScopeWrite, "goaler:write", "mcp:write":
			hasWrite = true
		}
	}
	if hasWrite {
		return ScopeRead + " " + ScopeWrite
	}
	if hasRead {
		return ScopeRead
	}
	return ScopeRead + " " + ScopeWrite
}

// ParseScopeSelection maps a consent/settings choice ("read" or "write") into
// a canonical scope string ("read" or "read write").
func ParseScopeSelection(choice string) string {
	switch strings.ToLower(strings.TrimSpace(choice)) {
	case "write", "read write", "read_write", "readwrite":
		return ScopeRead + " " + ScopeWrite
	default:
		return ScopeRead
	}
}

// HasScope reports whether scopeStr grants the required scope ("read" or "write").
func HasScope(scopeStr, required string) bool {
	parts := strings.Fields(scopeStr)
	if required == ScopeRead {
		return slices.Contains(parts, ScopeRead) || slices.Contains(parts, ScopeWrite)
	}
	return slices.Contains(parts, required)
}

// ScopeLabel returns a short human-readable label for Settings / consent UI.
func ScopeLabel(scopeStr string) string {
	if HasScope(scopeStr, ScopeWrite) {
		return "Read & write"
	}
	return "Read-only"
}
