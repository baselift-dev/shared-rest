package multiproject

import (
	"encoding/base64"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/verdent/shared-rest/internal/auth"
	"github.com/verdent/shared-rest/internal/compat"
	"github.com/verdent/shared-rest/internal/config"
)

func testConfig() config.Config {
	return config.Config{
		ProjectRefHeader:    "X-Supabase-Project-Ref",
		PublicPathPrefix:    "/p/",
		DBHost:              "shared-pgbouncer",
		DBPort:              "6432",
		DBUser:              "authenticator",
		DBPassword:          "pw",
		DBSSLMode:           "disable",
		DBNameTemplate:      "tenant_{project_ref}",
		JWTMasterSecret:     "master",
		Schemas:             []string{"public"},
		AllowedDBRoles:      map[string]bool{"anon": true},
		DefaultDBRole:       "anon",
		PoolMaxConns:        1,
		MaxBodyBytes:        1024,
		DatabaseURLTemplate: "",
	}
}

func TestResolveRequestFromSupabasePath(t *testing.T) {
	cfg := testConfig()
	req := httptest.NewRequest("GET", "/p/demo/rest/v1/widgets?select=id", nil)
	target, err := ResolveRequest(req, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if target.ProjectRef != "demo" || target.Path != "/widgets" {
		t.Fatalf("target = %#v", target)
	}
}

func TestResolveRequestRejectsHeaderMismatch(t *testing.T) {
	cfg := testConfig()
	req := httptest.NewRequest("GET", "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("X-Supabase-Project-Ref", "other")
	if _, err := ResolveRequest(req, cfg); err == nil {
		t.Fatal("path/header mismatch should fail")
	}
}

func TestRegistryBuildsTenantDSNAndProjectSecret(t *testing.T) {
	cfg := testConfig()
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err := registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.DBName != "tenant_demo" {
		t.Fatalf("db name = %q", project.DBName)
	}
	if !strings.Contains(project.DSN, "/tenant_demo?") {
		t.Fatalf("dsn = %q", project.DSN)
	}
	if project.JWTSecret != auth.DeriveSharedJWTSecret("master", "demo") {
		t.Fatal("project secret was not derived from master secret")
	}
	if project.CompatProfile != compat.V15 {
		t.Fatalf("default compatibility profile = %q", project.CompatProfile)
	}
}

func TestRegistryCompatibilityProfileOverrideAndValidation(t *testing.T) {
	cfg := testConfig()
	cfg.CompatProfile = compat.V15
	cfg.RegistryFile = filepath.Join(t.TempDir(), "projects.json")
	writeRegistryFile(t, cfg.RegistryFile, `{"projects":[{"ref":"demo","compat_profile":"12.2.3","status":"active"}]}`)
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err := registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.CompatProfile != compat.V12 {
		t.Fatalf("project compatibility profile = %q", project.CompatProfile)
	}

	writeRegistryFile(t, cfg.RegistryFile, `{"projects":[{"ref":"demo","compat_profile":"v14"}]}`)
	if _, err := NewRegistry(cfg); err == nil {
		t.Fatal("expected invalid registry compatibility profile error")
	}
}

func TestRegistryUsesConfiguredDefaultJWTSecretBeforeSharedDerivation(t *testing.T) {
	cfg := testConfig()
	cfg.JWTSecret = "single-project-secret"
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err := registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.JWTSecret != "single-project-secret" {
		t.Fatalf("jwt secret = %q", project.JWTSecret)
	}
}

func TestRegistryDecodesConfiguredBase64JWTSecret(t *testing.T) {
	cfg := testConfig()
	cfg.JWTSecretIsBase64 = true
	cfg.RegistryFile = filepath.Join(t.TempDir(), "projects.json")
	encoded := base64.StdEncoding.EncodeToString([]byte("configured-secret"))
	writeRegistryFile(t, cfg.RegistryFile, `{
	  "projects": [{
	    "ref": "demo",
	    "dsn": "postgres://example/tenant_demo",
	    "jwt_secret": "`+encoded+`",
	    "status": "active"
	  }]
	}`)
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err := registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.JWTSecret != "configured-secret" {
		t.Fatalf("jwt secret = %q", project.JWTSecret)
	}

	cfg.RegistryFile = ""
	registry, err = NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err = registry.Resolve("other")
	if err != nil {
		t.Fatal(err)
	}
	if project.JWTSecret != auth.DeriveSharedJWTSecret("master", "other") {
		t.Fatal("derived shared secret should not be base64-decoded")
	}
}

func TestRegistryRefreshesProjectFile(t *testing.T) {
	cfg := testConfig()
	cfg.RegistryFile = filepath.Join(t.TempDir(), "projects.json")
	cfg.RegistryRefreshInterval = time.Nanosecond
	writeRegistryFile(t, cfg.RegistryFile, `{
	  "projects": [{
	    "ref": "demo",
	    "dsn": "postgres://old.example/tenant_demo",
	    "jwt_secret": "old-secret",
	    "schemas": ["public"],
	    "status": "active"
	  }]
	}`)
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	project, err := registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.DSN != "postgres://old.example/tenant_demo" || project.JWTSecret != "old-secret" {
		t.Fatalf("initial project = %#v", project)
	}

	writeRegistryFile(t, cfg.RegistryFile, `{
	  "projects": [{
	    "ref": "demo",
	    "dsn": "postgres://new.example/tenant_demo",
	    "jwt_secret": "new-secret",
	    "schemas": ["public", "private"],
	    "status": "active"
	  }]
	}`)
	time.Sleep(time.Millisecond)
	project, err = registry.Resolve("demo")
	if err != nil {
		t.Fatal(err)
	}
	if project.DSN != "postgres://new.example/tenant_demo" || project.JWTSecret != "new-secret" {
		t.Fatalf("refreshed project = %#v", project)
	}
	if strings.Join(project.Schemas, ",") != "public,private" {
		t.Fatalf("schemas = %#v", project.Schemas)
	}

	writeRegistryFile(t, cfg.RegistryFile, `{
	  "projects": [{
	    "ref": "demo",
	    "dsn": "postgres://new.example/tenant_demo",
	    "status": "inactive"
	  }]
	}`)
	time.Sleep(time.Millisecond)
	if _, err := registry.Resolve("demo"); err == nil || !errors.Is(err, ErrProjectInactive) {
		t.Fatalf("inactive project err = %v", err)
	}
}

func TestRegistryConfiguredFileRejectsUnknownProjectBeforeDerivation(t *testing.T) {
	cfg := testConfig()
	cfg.RegistryFile = filepath.Join(t.TempDir(), "projects.json")
	writeRegistryFile(t, cfg.RegistryFile, `{"projects":[{"ref":"demo","status":"active"}]}`)
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}

	project, err := registry.Resolve("unknown")
	if !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("unknown project error = %v", err)
	}
	if project.Ref != "" || project.DBName != "" || project.DSN != "" || project.JWTSecret != "" || len(project.Schemas) != 0 || project.Status != "" {
		t.Fatalf("unknown project must not be derived: %#v", project)
	}
}

func TestRegistryRefreshFailsClosedOnMalformedFile(t *testing.T) {
	cfg := testConfig()
	cfg.RegistryFile = filepath.Join(t.TempDir(), "projects.json")
	cfg.RegistryRefreshInterval = time.Nanosecond
	writeRegistryFile(t, cfg.RegistryFile, `{"projects":[{"ref":"demo","status":"active"}]}`)
	registry, err := NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeRegistryFile(t, cfg.RegistryFile, `{"projects":[{"ref":"bad-ref"}]}`)
	time.Sleep(time.Millisecond)
	if _, err := registry.Resolve("demo"); err == nil || !strings.Contains(err.Error(), "refresh project registry") {
		t.Fatalf("malformed refresh err = %v", err)
	}
}

func writeRegistryFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
