package config

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultPort          = "8080"
	DefaultAllowedOrigin = "http://localhost:5173"
	MinAuthSecretLength  = 32
)

var disallowedSecrets = map[string]struct{}{
	"replace-with-a-strong-random-secret":                {},
	"realtime-chat-local-dev-secret-change-in-prod-2026": {},
	"changeme":                                           {},
	"secret":                                             {},
	"your-secret-here":                                   {},
	"password":                                           {},
}

// Config holds validated runtime settings for the HTTP server.
type Config struct {
	DatabaseURL   string
	AuthSecret    string
	Port          string
	AllowedOrigin string
	RedisURL      string
	InstanceID    string
	StaticDir     string
}

// LoadDotEnv loads KEY=VALUE pairs from the first readable .env file(s)
// without overriding variables already present in the environment.
func LoadDotEnv(paths ...string) {
	if len(paths) == 0 {
		paths = candidateDotEnvPaths()
	}
	for _, p := range paths {
		loadSingleDotEnv(p)
	}
}

func candidateDotEnvPaths() []string {
	var paths []string
	wd, err := os.Getwd()
	if err != nil {
		return []string{".env"}
	}
	dir := wd
	for range 5 {
		paths = append(paths, filepath.Join(dir, ".env"))
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return paths
}

func loadSingleDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
	if err := scanner.Err(); err != nil {
		return
	}
}

// ValidateAuthSecret rejects empty, short, or placeholder secrets.
func ValidateAuthSecret(secret string) error {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return errors.New("AUTH_SECRET is required and must not be empty")
	}
	if _, banned := disallowedSecrets[strings.ToLower(trimmed)]; banned {
		return errors.New("AUTH_SECRET uses an insecure placeholder value; set a real random secret")
	}
	if len(trimmed) < MinAuthSecretLength {
		return fmt.Errorf("AUTH_SECRET must be at least %d characters long", MinAuthSecretLength)
	}
	return nil
}

// ValidateAllowedOrigin ensures CORS is locked to a single concrete frontend origin.
func ValidateAllowedOrigin(origin string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(origin), "/")
	if trimmed == "" {
		return "", errors.New("ALLOWED_ORIGIN must not be empty")
	}
	if trimmed == "*" || strings.Contains(trimmed, "*") {
		return "", errors.New("ALLOWED_ORIGIN must be an explicit origin, not a wildcard")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("ALLOWED_ORIGIN %q must be a valid http(s) origin", origin)
	}
	if parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("ALLOWED_ORIGIN %q must not include a path, query, or fragment", origin)
	}
	return trimmed, nil
}

// Load reads environment variables (loading .env first if available) and validates all settings.
func Load() (Config, error) {
	LoadDotEnv()
	return FromLookup(os.Getenv)
}

// FromLookup parses and validates configuration using a custom lookup function.
func FromLookup(getenv func(string) string) (Config, error) {
	dsn := strings.TrimSpace(getenv("DATABASE_URL"))
	if dsn == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	secret := strings.TrimSpace(getenv("AUTH_SECRET"))
	if err := ValidateAuthSecret(secret); err != nil {
		return Config{}, err
	}

	port := strings.TrimSpace(getenv("PORT"))
	if port == "" {
		port = DefaultPort
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return Config{}, fmt.Errorf("PORT %q must be an integer between 1 and 65535", port)
	}

	rawOrigin := strings.TrimSpace(getenv("ALLOWED_ORIGIN"))
	if rawOrigin == "" {
		rawOrigin = strings.TrimSpace(getenv("RENDER_EXTERNAL_URL"))
	}
	if rawOrigin == "" {
		if rwDomain := strings.TrimSpace(getenv("RAILWAY_PUBLIC_DOMAIN")); rwDomain != "" {
			rawOrigin = "https://" + rwDomain
		}
	}
	if rawOrigin == "" {
		if flyApp := strings.TrimSpace(getenv("FLY_APP_NAME")); flyApp != "" {
			rawOrigin = "https://" + flyApp + ".fly.dev"
		}
	}
	if rawOrigin == "" {
		rawOrigin = DefaultAllowedOrigin
	}
	allowedOrigin, err := ValidateAllowedOrigin(rawOrigin)
	if err != nil {
		return Config{}, err
	}

	redisURL := strings.TrimSpace(getenv("REDIS_URL"))
	if redisURL != "" {
		parsedRedis, parseErr := url.Parse(redisURL)
		if parseErr != nil || (parsedRedis.Scheme != "redis" && parsedRedis.Scheme != "rediss") || parsedRedis.Host == "" {
			return Config{}, fmt.Errorf("REDIS_URL %q must be a valid redis:// or rediss:// URL", redisURL)
		}
	}

	instanceID := strings.TrimSpace(getenv("INSTANCE_ID"))
	staticDir := strings.TrimSpace(getenv("STATIC_DIR"))

	return Config{
		DatabaseURL:   dsn,
		AuthSecret:    secret,
		Port:          port,
		AllowedOrigin: allowedOrigin,
		RedisURL:      redisURL,
		InstanceID:    instanceID,
		StaticDir:     staticDir,
	}, nil
}

// TestDatabaseURL resolves the PostgreSQL DSN for automated tests,
// guaranteeing it points to chat_test and never to chat_db.
func TestDatabaseURL() (string, error) {
	LoadDotEnv()

	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		base := strings.TrimSpace(os.Getenv("DATABASE_URL"))
		if base == "" {
			return "", errors.New("TEST_DATABASE_URL is not set")
		}
		parsed, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("invalid DATABASE_URL: %w", err)
		}
		parsed.Path = "/chat_test"
		dsn = parsed.String()
	}

	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid TEST_DATABASE_URL: %w", err)
	}
	if strings.TrimPrefix(parsed.Path, "/") != "chat_test" {
		return "", fmt.Errorf("refusing to run tests against %q: test database must be chat_test", strings.TrimPrefix(parsed.Path, "/"))
	}
	return dsn, nil
}
