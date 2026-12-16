package mcp

import (
	"context"
	"net/http"
	"strings"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// Request channels name how an MCP write reached the server. They are the
// attribution the tools report; the store's decision channel is separate and
// is chosen by principal.decisionChannel.
const (
	ChannelChatGPT = "chatgpt"
	ChannelBearer  = "bearer"
)

// principal is the authenticated identity of one MCP request. Actor is the
// value every write records; Access identities use the console's operator
// form so the same person reads the same in both surfaces. Service is the
// Access connector's write author label. Client is the
// label the request reports about itself in its User-Agent: a hint, never a
// credential, and nothing branches on it (hk 8705).
type principal struct {
	Actor   string
	Service string
	Channel string
	Access  bool
	Client  string
}

// clientLabelMax is the longest client label a write records.
const clientLabelMax = 64

// validClientLabel reports whether s is a label the audit row can hold: at
// most 64 bytes of [A-Za-z0-9._-] and not credential-shaped. A token that a
// client accidentally put in its User-Agent or clientInfo is blanked, so it
// is never logged, stored, returned or forwarded in a note.
func validClientLabel(s string) bool {
	if len(s) == 0 || len(s) > clientLabelMax {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return guard.Reject(s) == nil
}

// clientLabel derives the self-reported client label from a request's
// User-Agent: its first product token, the text before the first '/' or
// space. The server is stateless, so the label is recomputed per request and
// never cached. A token that is empty, longer than 64 bytes or outside the
// label alphabet yields the empty label.
func clientLabel(r *http.Request) string {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if i := strings.IndexAny(ua, "/ "); i >= 0 {
		ua = ua[:i]
	}
	ua = strings.TrimSpace(ua)
	if !validClientLabel(ua) {
		return ""
	}
	return ua
}

// decisionChannel is the route an MCP answer came through, recorded as the
// answer's channel: the chatgpt (dots) channel or any other MCP caller.
func (p principal) decisionChannel() string {
	if p.Channel == ChannelChatGPT {
		return store.DecisionChannelDots
	}
	return store.DecisionChannelMCP
}

type principalKey struct{}

func withPrincipal(ctx context.Context, p principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalFrom(ctx context.Context) (principal, bool) {
	p, ok := ctx.Value(principalKey{}).(principal)
	return p, ok
}

// authenticate accepts an hk bearer token first, keeping that credential
// exactly as it was, then a Cloudflare Access email assertion when the MCP
// Access verifier is configured. Service-token identities are not a
// credential for this path: they have no email and are refused.
func authenticate(r *http.Request, tokens api.Tokens, access *cfaccess.Verifier, accessServices map[string]string) (principal, bool) {
	client := clientLabel(r)
	if actor, ok := tokens.Client(r); ok {
		return principal{Actor: actor, Channel: ChannelBearer, Client: client}, true
	}
	if access == nil {
		return principal{}, false
	}
	identity, ok := access.AuthenticatedIdentity(r)
	if !ok || identity.ServiceName != "" {
		return principal{}, false
	}
	email := strings.TrimSpace(identity.Email)
	if email == "" {
		return principal{}, false
	}
	service := accessService(identity, accessServices)
	if service == "" {
		return principal{}, false
	}
	return principal{Actor: "operator:" + email, Channel: ChannelChatGPT, Access: true, Service: service, Client: client}, true
}

// accessService resolves the service label for an authenticated Access identity.
func accessService(identity cfaccess.Identity, services map[string]string) string {
	return services[identity.AUD]
}
