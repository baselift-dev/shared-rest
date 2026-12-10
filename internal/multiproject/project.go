package multiproject

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/verdent/shared-rest/internal/auth"
	"github.com/verdent/shared-rest/internal/compat"
	"github.com/verdent/shared-rest/internal/config"
)

var RefPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,39}$`)

var (
	ErrProjectNotFound = errors.New("project not found")
	ErrProjectInactive = errors.New("project is not active")
)

type ProjectResolveError struct {
	Ref  string
	Kind error
}

func (e *ProjectResolveError) Error() string {
	if errors.Is(e.Kind, ErrProjectNotFound) {
		return fmt.Sprintf("project %q not found", e.Ref)
	}
	return fmt.Sprintf("project %q is not active", e.Ref)
}

func (e *ProjectResolveError) Unwrap() error { return e.Kind }

type Project struct {
	Ref           string         `json:"ref"`
	DBName        string         `json:"db_name"`
	DSN           string         `json:"dsn"`
	JWTSecret     string         `json:"jwt_secret"`
	Schemas       []string       `json:"schemas"`
	Status        string         `json:"status"`
	CompatProfile compat.Profile `json:"compat_profile,omitempty"`
}

type Registry struct {
	cfg         config.Config
	mu          sync.RWMutex
	projects    map[string]Project
	lastRefresh time.Time
}

func NewRegistry(cfg config.Config) (*Registry, error) {
	r := &Registry{cfg: cfg, projects: map[string]Project{}}
	if cfg.RegistryFile == "" {
		return r, nil
	}
	projects, err := loadRegistryFile(cfg.RegistryFile)
	if err != nil {
		return nil, err
	}
	r.projects = projects
	r.lastRefresh = time.Now()
	return r, nil
}

func loadRegistryFile(path string) (map[string]Project, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Projects []Project `json:"projects"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	projects := make(map[string]Project, len(file.Projects))
	for _, project := range file.Projects {
		if !RefPattern.MatchString(project.Ref) {
			return nil, fmt.Errorf("invalid project ref %q in registry", project.Ref)
		}
		if project.CompatProfile != "" {
			profile, err := compat.Parse(string(project.CompatProfile))
			if err != nil {
				return nil, fmt.Errorf("invalid compatibility profile for project %q: %w", project.Ref, err)
			}
			project.CompatProfile = profile
		}
		projects[project.Ref] = project
	}
	return projects, nil
}

func (r *Registry) Refresh() error {
	if r.cfg.RegistryFile == "" {
		return nil
	}
	projects, err := loadRegistryFile(r.cfg.RegistryFile)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.projects = projects
	r.lastRefresh = time.Now()
	r.mu.Unlock()
	return nil
}

func (r *Registry) refreshIfNeeded() error {
	if r.cfg.RegistryFile == "" || r.cfg.RegistryRefreshInterval <= 0 {
		return nil
	}
	r.mu.RLock()
	lastRefresh := r.lastRefresh
	r.mu.RUnlock()
	if !lastRefresh.IsZero() && time.Since(lastRefresh) < r.cfg.RegistryRefreshInterval {
		return nil
	}
	return r.Refresh()
}

func (r *Registry) Resolve(ref string) (Project, error) {
	if !RefPattern.MatchString(ref) {
		return Project{}, fmt.Errorf("invalid project ref %q", ref)
	}
	if err := r.refreshIfNeeded(); err != nil {
		return Project{}, fmt.Errorf("refresh project registry: %w", err)
	}
	r.mu.RLock()
	project, ok := r.projects[ref]
	r.mu.RUnlock()
	if !ok {
		// A configured registry is authoritative. Dynamic project derivation is
		// retained only for the explicit no-registry single-process mode.
		if r.cfg.RegistryFile != "" {
			return Project{}, &ProjectResolveError{Ref: ref, Kind: ErrProjectNotFound}
		}
		project = Project{Ref: ref}
	}
	if project.Status != "" && project.Status != "active" {
		return Project{}, &ProjectResolveError{Ref: ref, Kind: ErrProjectInactive}
	}
	if project.DBName == "" {
		project.DBName = strings.ReplaceAll(r.cfg.DBNameTemplate, "{project_ref}", ref)
	}
	if project.DSN == "" {
		project.DSN = r.buildDSN(project)
	}
	configuredJWTSecret := project.JWTSecret != ""
	if project.JWTSecret == "" && r.cfg.JWTSecret != "" {
		project.JWTSecret = r.cfg.JWTSecret
	}
	if project.JWTSecret == "" && r.cfg.JWTMasterSecret != "" {
		project.JWTSecret = auth.DeriveSharedJWTSecret(r.cfg.JWTMasterSecret, ref)
	}
	if configuredJWTSecret && r.cfg.JWTSecretIsBase64 {
		secret, err := decodeJWTSecret(project.JWTSecret)
		if err != nil {
			return Project{}, fmt.Errorf("decode jwt secret for project %q: %w", ref, err)
		}
		project.JWTSecret = secret
	}
	if len(project.Schemas) == 0 {
		project.Schemas = append([]string(nil), r.cfg.Schemas...)
	}
	if project.CompatProfile == "" {
		project.CompatProfile = compat.Effective(r.cfg.CompatProfile)
	}
	return project, nil
}

func decodeJWTSecret(raw string) (string, error) {
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return string(decoded), nil
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(raw); err == nil {
		return string(decoded), nil
	}
	if decoded, err := base64.URLEncoding.DecodeString(raw); err == nil {
		return string(decoded), nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

func (r *Registry) buildDSN(project Project) string {
	if r.cfg.DatabaseURLTemplate != "" {
		repl := strings.NewReplacer(
			"{project_ref}", project.Ref,
			"{db_name}", project.DBName,
			"{db_user}", r.cfg.DBUser,
			"{db_password}", url.QueryEscape(r.cfg.DBPassword),
		)
		return repl.Replace(r.cfg.DatabaseURLTemplate)
	}
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(r.cfg.DBUser, r.cfg.DBPassword),
		Host:   r.cfg.DBHost + ":" + r.cfg.DBPort,
		Path:   "/" + project.DBName,
	}
	q := u.Query()
	q.Set("sslmode", r.cfg.DBSSLMode)
	u.RawQuery = q.Encode()
	return u.String()
}

type RequestTarget struct {
	ProjectRef string
	APIRoot    string
	Path       string
}

func ResolveRequest(r *http.Request, cfg config.Config) (RequestTarget, error) {
	var target RequestTarget
	target.Path = r.URL.Path
	if cfg.PublicPathPrefix != "" && strings.HasPrefix(r.URL.Path, cfg.PublicPathPrefix) {
		trimmed := strings.TrimPrefix(r.URL.Path, cfg.PublicPathPrefix)
		parts := strings.SplitN(strings.TrimLeft(trimmed, "/"), "/", 2)
		if len(parts) == 0 || parts[0] == "" {
			return target, errors.New("missing project ref in path")
		}
		target.ProjectRef = parts[0]
		rest := "/"
		if len(parts) == 2 {
			rest = "/" + parts[1]
		}
		if strings.HasPrefix(rest, "/rest/v1") {
			target.APIRoot = cfg.PublicPathPrefix + target.ProjectRef + "/rest/v1"
			rest = strings.TrimPrefix(rest, "/rest/v1")
			if rest == "" {
				rest = "/"
			}
		}
		target.Path = rest
	}

	headerRef := strings.TrimSpace(r.Header.Get(cfg.ProjectRefHeader))
	if headerRef == "" {
		headerRef = strings.TrimSpace(r.Header.Get("x-project-ref"))
	}
	if target.ProjectRef == "" {
		target.ProjectRef = headerRef
	} else if headerRef != "" && headerRef != target.ProjectRef {
		return target, errors.New("project ref mismatch between path and header")
	}
	if target.ProjectRef == "" {
		target.ProjectRef = strings.TrimSpace(cfg.DefaultProjectRef)
	}
	if target.ProjectRef == "" {
		return target, errors.New("missing project ref")
	}
	if !RefPattern.MatchString(target.ProjectRef) {
		return target, fmt.Errorf("invalid project ref %q", target.ProjectRef)
	}
	if target.APIRoot == "" {
		target.APIRoot = "/"
	}
	if target.Path == "" {
		target.Path = "/"
	}
	return target, nil
}
