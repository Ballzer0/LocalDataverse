package identity

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

func TestEntraVerify(t *testing.T) {
	const tenant = "12345678-1234-1234-1234-123456789abc"
	const user = "22345678-1234-1234-1234-123456789abc"
	const api = "32345678-1234-1234-1234-123456789abc"
	const group = "42345678-1234-1234-1234-123456789abc"
	const issuer = "https://login.microsoftonline.com/" + tenant + "/v2.0"
	ctx := context.Background()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	verifier := newEntra(tenant, "user_impersonation", oidc.NewVerifier(issuer,
		&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, config(api)))
	now := time.Now().Unix()
	tests := []struct {
		name       string
		update     map[string]any
		reject     bool
		wantGroups []string
	}{
		{"delegated group claims", nil, false, []string{group}},
		{"application roles do not grant groups", map[string]any{"groups": nil, "roles": []string{"SystemAdministrator"}}, false, []string{}},
		{"app-only token", map[string]any{"scp": nil, "idtyp": "app"}, true, nil},
		{"wrong scope", map[string]any{"scp": "other user_impersonation.read"}, true, nil},
		{"wrong audience", map[string]any{"aud": user}, true, nil},
		{"multiple audiences", map[string]any{"aud": []string{api, user}}, true, nil},
		{"wrong issuer", map[string]any{"iss": "https://example.org"}, true, nil},
		{"wrong tenant", map[string]any{"tid": user}, true, nil},
		{"legacy token version", map[string]any{"ver": "1.0"}, true, nil},
		{"invalid user id", map[string]any{"oid": "invalid"}, true, nil},
		{"invalid group id", map[string]any{"groups": []string{"invalid"}}, true, nil},
		{"expired", map[string]any{"exp": now - 3600}, true, nil},
		{"not yet valid", map[string]any{"nbf": now + 20}, true, nil},
		{"missing not before", map[string]any{"nbf": nil}, true, nil},
		{"distributed group overage", map[string]any{"_claim_names": map[string]string{"groups": "src1"}}, true, nil},
		{"boolean group overage", map[string]any{"hasgroups": true}, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := map[string]any{"tid": tenant, "oid": user, "sub": "subject", "iss": issuer, "aud": api, "ver": "2.0", "scp": "user_impersonation other", "nbf": now - 60, "exp": now + 600, "groups": []string{group, group}}
			for k, v := range tt.update {
				claims[k] = v
			}
			got, err := verifier.Verify(ctx, signClaims(t, key, claims))
			if tt.reject {
				if err == nil || got.ObjectID != "" || len(got.Groups) > 0 {
					t.Fatalf("expected rejection, got %#v, %v", got, err)
				}
				return
			}
			if err != nil || got.TenantID != tenant || got.ObjectID != user || !reflect.DeepEqual(got.Groups, tt.wantGroups) {
				t.Fatalf("unexpected result: %#v, %v", got, err)
			}
		})
	}
}

func signClaims(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	data := b64([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + b64(body)
	hash := sha256.Sum256([]byte(data))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	return data + "." + b64(sig)
}

func TestEntraRejectsUntrustedSigningKey(t *testing.T) {
	const tenant = "12345678-1234-1234-1234-123456789abc"
	const user = "22345678-1234-1234-1234-123456789abc"
	const api = "32345678-1234-1234-1234-123456789abc"
	const issuer = "https://login.microsoftonline.com/" + tenant + "/v2.0"
	trusted, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	handler := newEntra(tenant, "access_as_user", oidc.NewVerifier(issuer,
		&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&trusted.PublicKey}}, config(api)))
	now := time.Now().Unix()
	claims := map[string]any{"tid": tenant, "oid": user, "sub": "subject", "iss": issuer,
		"aud": api, "ver": "2.0", "scp": "access_as_user", "nbf": now - 60, "exp": now + 600}
	if result, err := handler.Verify(context.Background(), signClaims(t, untrusted, claims)); err == nil || result.ObjectID != "" {
		t.Fatalf("wanted rejected identity, got %#v / %v", result, err)
	}
}

func TestEntraConfigRejectsAmbiguousIdentity(t *testing.T) {
	const tenant = "12345678-1234-1234-1234-123456789abc"
	const api = "32345678-1234-1234-1234-123456789abc"
	for _, args := range [][3]string{{"common", api, "read"}, {tenant, "api://" + api, "read"}, {tenant, api, "read write"}, {tenant, api, ""}} {
		if _, err := NewEntra(context.Background(), args[0], args[1], args[2]); err == nil {
			t.Fatalf("expected configuration rejection for %v", args)
		}
	}
}
