package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odigos-io/odigos/central-backend/graph/model"
	"github.com/odigos-io/odigos/central-backend/internal/logger"
	"github.com/odigos-io/odigos/central-backend/internal/utils"
)

// roleWrite records one realm-role mutation Keycloak received, so a test can
// assert which account it landed on.
type roleWrite struct {
	userID string
	role   string
	added  bool
}

// updateUserKeycloak serves the admin endpoints UpdateUser walks through for the
// users in roles (user ID -> realm role). Unlike fakeKeycloak it honours the
// ?email= filter on the user search, which is how AddRealmRoleToUser and
// RemoveRealmRoleFromUser resolve the account they write to.
func updateUserKeycloak(t *testing.T, roles map[string]string, writes *[]roleWrite) *httptest.Server {
	t.Helper()
	// The handlers run on the server's goroutines, so everything they touch is
	// taken under mu.
	var mu sync.Mutex
	emailFor := func(userID string) string { return userID + "@example.com" }
	userRep := func(userID string) map[string]any {
		return map[string]any{"id": userID, "username": userID, "email": emailFor(userID)}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /realms/master/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "admin-token"})
	})
	// Creating an account registers it under an id derived from its email, so
	// the role assignment CreateUser does next resolves it like a real realm would.
	mux.HandleFunc("POST /admin/realms/master/users", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Email string `json:"email"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		roles[strings.TrimSuffix(payload.Email, "@example.com")] = ""
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /admin/realms/master/users", func(w http.ResponseWriter, r *http.Request) {
		wanted := r.URL.Query().Get("email")
		users := []map[string]any{}
		mu.Lock()
		for userID := range roles {
			if wanted == "" || strings.EqualFold(wanted, emailFor(userID)) {
				users = append(users, userRep(userID))
			}
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(users)
	})
	mux.HandleFunc("GET /admin/realms/master/roles/{role}", func(w http.ResponseWriter, r *http.Request) {
		role := r.PathValue("role")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "role-" + role, "name": role})
	})
	mux.HandleFunc("GET /admin/realms/master/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(userRep(r.PathValue("id")))
	})
	mux.HandleFunc("PUT /admin/realms/master/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /admin/realms/master/users/{id}/logout", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /admin/realms/master/users/{id}/role-mappings/realm", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		role := roles[r.PathValue("id")]
		mu.Unlock()
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": role}})
	})
	recordRoleWrite := func(added bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var payload []struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			for _, role := range payload {
				*writes = append(*writes, roleWrite{userID: r.PathValue("id"), role: role.Name, added: added})
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("POST /admin/realms/master/users/{id}/role-mappings/realm", recordRoleWrite(true))
	mux.HandleFunc("DELETE /admin/realms/master/users/{id}/role-mappings/realm", recordRoleWrite(false))
	// Teams / compute platforms / password-change lookups are best-effort in
	// mapKeycloakUserToModel; a 404 exercises their tolerant paths.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func newUpdateUserService(t *testing.T, roles map[string]string, writes *[]roleWrite) *UserService {
	t.Helper()
	logger.InitLogger()
	server := updateUserKeycloak(t, roles, writes)
	t.Setenv("KEYCLOAK_HOST", server.URL)
	for userID := range roles {
		id := userID
		t.Cleanup(func() {
			utils.GlobalTokenRevocations.Clear(id)
			utils.InvalidateAuthCaches(id)
		})
	}
	return NewUserService(NewAdminService(&AdminCredentials{Username: "admin", Password: "admin"}))
}

func writeInput(email string, role model.Role) *model.WriteUserInput {
	return &model.WriteUserInput{Email: &email, Role: &role}
}

// Owners rank above admins, so an admin cannot change an owner's role. Without
// this an admin can demote the owner to viewer, which both revokes the owner's
// sessions and strips the role that deleteUser and resetUserPassword protect.
func TestUpdateUserRefusesOwnerRoleChangeByAdmin(t *testing.T) {
	const callerID, ownerID = "admin-caller", "owner-user"
	var writes []roleWrite
	svc := newUpdateUserService(t, map[string]string{callerID: "admin", ownerID: "owner"}, &writes)

	ctx := utils.SetTokenInContext(context.Background(), jwtFor(t, callerID, time.Now(), "admin"))
	res, err := svc.UpdateUser(ctx, ownerID, writeInput(ownerID+"@example.com", model.RoleViewer))
	if err != nil {
		t.Fatalf("UpdateUser() error = %v", err)
	}
	if res.Success {
		t.Fatal("UpdateUser() should refuse to let an admin change an owner's role")
	}
	if len(writes) != 0 {
		t.Fatalf("a refused update must not write any role, got %+v", writes)
	}
	if utils.GlobalTokenRevocations.NotBefore(ownerID) != 0 {
		t.Fatal("a refused update must not revoke the owner's tokens")
	}
}

// An admin must not be able to grant the owner role, which is how an admin
// would escalate itself past the owner-only checks on the sibling mutations.
func TestUpdateUserRefusesGrantingOwnerRoleByAdmin(t *testing.T) {
	const callerID = "self-admin"
	var writes []roleWrite
	svc := newUpdateUserService(t, map[string]string{callerID: "admin"}, &writes)

	ctx := utils.SetTokenInContext(context.Background(), jwtFor(t, callerID, time.Now(), "admin"))
	res, err := svc.UpdateUser(ctx, callerID, writeInput(callerID+"@example.com", model.RoleOwner))
	if err != nil {
		t.Fatalf("UpdateUser() error = %v", err)
	}
	if res.Success {
		t.Fatal("UpdateUser() should refuse to let an admin grant itself the owner role")
	}
	for _, w := range writes {
		if w.added && strings.EqualFold(w.role, "owner") {
			t.Fatalf("the owner role must not be assigned, got %+v", writes)
		}
	}
}

// The same refusal applies to createUser: it returns the generated password of
// an account created without one, so minting an owner would hand an admin a
// working owner session.
func TestCreateUserRefusesOwnerRoleByAdmin(t *testing.T) {
	const callerID = "admin-caller"
	var writes []roleWrite
	svc := newUpdateUserService(t, map[string]string{callerID: "admin"}, &writes)

	ctx := utils.SetTokenInContext(context.Background(), jwtFor(t, callerID, time.Now(), "admin"))
	_, err := svc.CreateUser(ctx, writeInput("new-owner@example.com", model.RoleOwner))
	if err == nil {
		t.Fatal("CreateUser() should refuse to let an admin create an owner")
	}
	for _, w := range writes {
		if w.added && strings.EqualFold(w.role, "owner") {
			t.Fatalf("the owner role must not be assigned, got %+v", writes)
		}
	}
}

// An owner may still change another owner's role; the refusals above are about
// the caller's rank, not the operation.
func TestUpdateUserAllowsOwnerToChangeOwnerRole(t *testing.T) {
	const callerID, targetID = "owner-caller", "other-owner"
	var writes []roleWrite
	svc := newUpdateUserService(t, map[string]string{callerID: "owner", targetID: "owner"}, &writes)

	ctx := utils.SetTokenInContext(context.Background(), jwtFor(t, callerID, time.Now(), "owner"))
	res, err := svc.UpdateUser(ctx, targetID, writeInput(targetID+"@example.com", model.RoleAdmin))
	if err != nil {
		t.Fatalf("UpdateUser() error = %v", err)
	}
	if !res.Success {
		t.Fatalf("UpdateUser() success = false, error = %v", *res.Error)
	}
	var added bool
	for _, w := range writes {
		if w.userID != targetID {
			t.Fatalf("role writes must target %s, got %+v", targetID, writes)
		}
		added = added || (w.added && strings.EqualFold(w.role, "admin"))
	}
	if !added {
		t.Fatalf("expected the admin role to be assigned, got %+v", writes)
	}
}

// The role calls resolve the account by email, so a caller-supplied email that
// belongs to someone else must not redirect the write: the update has to land on
// the user the userID named, which is the user every other field is applied to.
func TestUpdateUserAppliesRoleToTheUserIDNamed(t *testing.T) {
	const callerID, targetID, bystanderID = "admin-caller", "target-maintainer", "bystander-maintainer"
	var writes []roleWrite
	svc := newUpdateUserService(t, map[string]string{
		callerID:    "admin",
		targetID:    "maintainer",
		bystanderID: "maintainer",
	}, &writes)

	ctx := utils.SetTokenInContext(context.Background(), jwtFor(t, callerID, time.Now(), "admin"))
	res, err := svc.UpdateUser(ctx, targetID, writeInput(bystanderID+"@example.com", model.RoleViewer))
	if err != nil {
		t.Fatalf("UpdateUser() error = %v", err)
	}
	if !res.Success {
		t.Fatalf("UpdateUser() success = false, error = %v", *res.Error)
	}
	if len(writes) == 0 {
		t.Fatal("expected the role change to be written")
	}
	for _, w := range writes {
		if w.userID != targetID {
			t.Fatalf("role writes must target %s, not %s: %+v", targetID, w.userID, writes)
		}
	}
}
