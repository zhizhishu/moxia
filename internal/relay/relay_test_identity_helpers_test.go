package relay

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	dbmodel "github.com/zhizhishu/moxia/internal/model"
	"github.com/zhizhishu/moxia/internal/op"
)

var relayTestPrincipalSeq atomic.Int64

// seedRelayTestPrincipal creates a real authenticated user + API key so handler
// tests exercise the same non-zero principal and dispatch-guard contract as
// production instead of injecting owner-less 0/0 identities.
func seedRelayTestPrincipal(t *testing.T) (dbmodel.APIKey, dbmodel.User) {
	t.Helper()
	n := relayTestPrincipalSeq.Add(1)
	name := fmt.Sprintf("relay-principal-%d", n)
	user, err := op.UserCreate(dbmodel.UserCreateRequest{
		Username: name,
		Password: "relay-principal-password",
		Role:     dbmodel.UserRoleUser,
		Status:   dbmodel.UserStatusActive,
		Balance:  100,
	}, context.Background())
	if err != nil {
		t.Fatalf("create test user %s: %v", name, err)
	}
	key := dbmodel.APIKey{
		UserID:  user.ID,
		Name:    name + "-key",
		APIKey:  "sk-moxia-" + name,
		Enabled: true,
	}
	if err := op.APIKeyCreate(&key, context.Background()); err != nil {
		t.Fatalf("create test api key %s: %v", name, err)
	}
	return key, user
}
