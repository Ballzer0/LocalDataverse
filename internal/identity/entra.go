// Package identity authenticates callers and supplies identity facts, not local roles.
package identity

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Principal identifies the tenant-local user and groups attested by the issuer.
type Principal struct {
	TenantID, ObjectID string
	Groups             []string
}

type Verifier interface {
	Verify(context.Context, string) (Principal, error)
}

type Entra struct {
	tenantID, scope string
	verifier        *oidc.IDTokenVerifier
	now             func() time.Time
}

var guid = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// NewEntra configures a single-tenant Microsoft Entra v2 delegated access-token
// verifier. Audience is the API application (client) ID and scope is the bare
// delegated scope name in the scp claim, not an OAuth scope URI.
func NewEntra(ctx context.Context, tenantID, audience, scope string) (*Entra, error) {
	if !guid.MatchString(tenantID) || !guid.MatchString(audience) ||
		scope == "" || strings.ContainsAny(scope, " /\t\n\r") {
		return nil, errors.New("Entra requires a tenant GUID, API client GUID, and bare delegated scope")
	}
	tenantID = strings.ToLower(tenantID)
	issuer := "https://login.microsoftonline.com/" + tenantID + "/v2.0"
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("discover Entra tenant: %w", err)
	}
	return newEntra(tenantID, scope, provider.Verifier(config(strings.ToLower(audience)))), nil
}

func config(audience string) *oidc.Config {
	return &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}}
}

func newEntra(tenantID, scope string, verifier *oidc.IDTokenVerifier) *Entra {
	return &Entra{tenantID: tenantID, scope: scope, verifier: verifier, now: time.Now}
}

// Verify accepts a raw Bearer token. Entra application roles and all other
// capability claims are deliberately ignored; authorization is local only.
func (e *Entra) Verify(ctx context.Context, raw string) (Principal, error) {
	var none Principal
	if raw == "" || len(raw) > 32*1024 {
		return none, errors.New("missing or oversized access token")
	}
	token, err := e.verifier.Verify(ctx, raw)
	if err != nil {
		return none, fmt.Errorf("verify Entra token: %w", err)
	}
	var claims struct {
		TID          string         `json:"tid"`
		OID          string         `json:"oid"`
		Version      string         `json:"ver"`
		Scope        string         `json:"scp"`
		IdentityType string         `json:"idtyp"`
		NotBefore    *int64         `json:"nbf"`
		Groups       []string       `json:"groups"`
		HasGroups    *bool          `json:"hasgroups"`
		ClaimNames   map[string]any `json:"_claim_names"`
	}
	if err := token.Claims(&claims); err != nil {
		return none, errors.New("invalid Entra claims")
	}
	if claims.Version != "2.0" || !strings.EqualFold(claims.TID, e.tenantID) || !guid.MatchString(claims.OID) ||
		claims.IdentityType == "app" || claims.NotBefore == nil || *claims.NotBefore <= 0 ||
		time.Unix(*claims.NotBefore, 0).After(e.now()) ||
		len(token.Audience) != 1 {
		return none, errors.New("invalid tenant, user, audience or token validity")
	}
	found := false
	for _, scope := range strings.Fields(claims.Scope) {
		if scope == e.scope {
			found = true
			break
		}
	}
	if !found {
		return none, errors.New("required delegated API scope is missing")
	}
	if _, overage := claims.ClaimNames["groups"]; overage || (claims.HasGroups != nil && *claims.HasGroups) {
		return none, errors.New("Entra group overage is not supported")
	}
	groups := make([]string, 0, len(claims.Groups))
	seen := make(map[string]struct{}, len(claims.Groups))
	for _, group := range claims.Groups {
		if !guid.MatchString(group) {
			return none, errors.New("invalid Entra group ID")
		}
		group = strings.ToLower(group)
		if _, duplicate := seen[group]; !duplicate {
			groups = append(groups, group)
			seen[group] = struct{}{}
		}
	}
	return Principal{TenantID: e.tenantID, ObjectID: strings.ToLower(claims.OID), Groups: groups}, nil
}
