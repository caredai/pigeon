package app

import (
	"context"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/crypto"
	"github.com/caredai/pigeon/libs/neon/storcon"
)

func TestStorconTokens(t *testing.T) {
	cfg := validConfig(t, RoleWorker)
	signer, err := cfg.signer()
	if err != nil {
		t.Fatal(err)
	}
	tok, err := StorconTokens(signer).Token(context.Background(), storcon.ScopePageServerAPI)
	if err != nil {
		t.Fatal(err)
	}
	var claims crypto.StorageClaims
	if err := crypto.Verify(tok, crypto.JWKS{Keys: []crypto.JWK{signer.JWK()}}, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Scope != "pageserverapi" || time.Until(time.Unix(claims.ExpiresAt, 0)) > storconTokenTTL {
		t.Fatalf("%+v", claims)
	}
}
